package consensus

import (
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"time"

	ethcommon "github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/common/hexutil"

	"github.com/ouripoupko/ibc-go/common"
	"github.com/ouripoupko/ibc-go/compiler"
	"github.com/ouripoupko/ibc-go/consensus/cordial"
	"github.com/ouripoupko/ibc-go/execution"
	"github.com/ouripoupko/ibc-go/identity"
)

// Guest partners (docs/consensus.md, §11). A guest joins a contract like a
// partner, but takes no part in its consensus: the guest's node keeps no
// state, and sends the guest's transactions and reads to a host, one of the
// contract's members. The hosts order the guest's transactions with their
// own, and the host the guest joined through sends the guest's node every
// reply of the contract, so the guest's apps hear what the partners' apps
// hear.

// guestTimeout bounds a request from a guest's node to a host.
var guestTimeout = 30 * time.Second

// ErrNotGuest is returned for a guest's operation on a contract the agent is
// not a guest of.
var ErrNotGuest = errors.New("not a guest of this contract")

// pendingJoin is a join sent to a member, waiting for the members' welcome:
// its id, the member it went to (a guest's Host), and the agent's signed
// choice to make its copy public, which applies once it holds one.
type pendingJoin struct {
	TxID   string            `json:"txId"`
	Host   ethcommon.Address `json:"host,omitempty"`
	Member ethcommon.Address `json:"member"`
	// SourceHash is the source hash the join names.
	SourceHash ethcommon.Hash          `json:"sourceHash"`
	Publish    *identity.SignedPublish `json:"publish,omitempty"`
}

func (r *Router) pendingKey(agent ethcommon.Address, contract string) []byte {
	k := append([]byte("ibc/gj/"), agent.Bytes()...)
	k = binary.AppendUvarint(k, uint64(len(contract)))
	return append(k, contract...)
}

func (r *Router) savePending(agent ethcommon.Address, contract string, p pendingJoin) error {
	raw, _ := json.Marshal(p)
	return r.cfg.DB.Put(r.pendingKey(agent, contract), raw)
}

func (r *Router) pending(agent ethcommon.Address, contract string) (*pendingJoin, error) {
	k := r.pendingKey(agent, contract)
	if ok, err := r.cfg.DB.Has(k); err != nil || !ok {
		return nil, err
	}
	raw, err := r.cfg.DB.Get(k)
	if err != nil {
		return nil, err
	}
	var p pendingJoin
	return &p, json.Unmarshal(raw, &p)
}

func (r *Router) deletePending(agent ethcommon.Address, contract string) error {
	return r.cfg.DB.Delete(r.pendingKey(agent, contract))
}

// hostsOf returns the members of a configuration as a guest's hosts.
func hostsOf(cfg *cordial.Config) []execution.Host {
	out := make([]execution.Host, len(cfg.Members))
	for i, m := range cfg.Members {
		out[i] = execution.Host{Agent: m.Agent, NodeKey: m.NodeKey, Node: m.Node}
	}
	return out
}

// toHost sends a guest's message to its hosts: the host it joined through
// first, then the others, until one answers. A host's refusal is final.
func (r *Router) toHost(ctx context.Context, contract string, e execution.GuestEntry, msg map[string]any) ([]byte, error) {
	hosts := slices.Clone(e.Hosts)
	slices.SortStableFunc(hosts, func(a, b execution.Host) int {
		switch {
		case a.Agent == e.Host:
			return -1
		case b.Agent == e.Host:
			return 1
		}
		return 0
	})
	var errs []error
	for _, h := range hosts {
		body, err := r.cfg.Sender.Send(ctx, request(h.Node, h.Agent, contract, msg))
		if err != nil {
			errs = append(errs, fmt.Errorf("host %s: %w", h.Node, err))
			continue
		}
		if m := replyMessage(body); m != "" {
			return nil, errors.New(m)
		}
		return body, nil
	}
	if len(errs) == 0 {
		return nil, errors.New("the contract has no hosts")
	}
	return nil, fmt.Errorf("no host answered: %w", errors.Join(errs...))
}

// guestSubmit sends a guest's transaction to a host.
func (r *Router) guestSubmit(agent ethcommon.Address, contract string, e execution.GuestEntry, stx identity.SignedTx, id ethcommon.Hash) (string, error) {
	switch stx.Tx.Kind {
	case identity.KindCall:
	case identity.KindLeave:
	case identity.KindUpdateAddress:
	case identity.KindJoin:
		return "", fmt.Errorf("%s is already a guest of this contract", agent.Hex())
	default:
		return "", fmt.Errorf("a guest does not %s: leave, and join again", stx.Tx.Kind)
	}
	if err := r.cfg.Execution.ExpectOwn(agent.Hex(), stx); err != nil {
		return "", err
	}
	ctx, cancel := context.WithTimeout(context.Background(), guestTimeout)
	defer cancel()
	if _, err := r.toHost(ctx, contract, e, map[string]any{"type": "tx", "tx": stx}); err != nil {
		return "", err
	}
	if stx.Tx.Kind == identity.KindLeave {
		// The guest's node forgets the contract at once; a guest's leave is
		// always approved. It hears of it no more, so it counts it finalized.
		if err := r.cfg.Execution.ConfirmOwn(agent.Hex(), id); err != nil {
			return "", err
		}
		if err := r.cfg.Execution.RemoveGuest(agent.Hex(), contract); err != nil {
			return "", err
		}
		r.cfg.Publisher.Publish(agent.Hex(), execution.Reply{Request: id.Hex(), Contract: &contract,
			Action: execution.ActionLeave, Reply: true})
	}
	return id.Hex(), nil
}

// Read runs a read for a guest: a host runs it on its copy of the
// contract, as the guest. A contract's refusal (a revert) comes back as a
// *common.ContractError, as for a partner's read.
func (r *Router) Read(ctx context.Context, agent, contract string, to *ethcommon.Address, data []byte) ([]byte, error) {
	addr, err := parseAgent(agent)
	if err != nil {
		return nil, err
	}
	e, ok, err := r.cfg.Execution.Guest(agent, contract)
	if err != nil {
		return nil, err
	}
	if !ok {
		return nil, ErrNotGuest
	}
	var call execution.Record
	call.SetCall(to, data)
	body, err := r.toHost(ctx, contract, e, map[string]any{"type": "read", "guest": addr, "to": call.To, "data": call.Data})
	if err != nil {
		return nil, err
	}
	var reply struct {
		Value  string `json:"value"`
		Error  string `json:"error"`
		Revert string `json:"revert"`
	}
	if err := json.Unmarshal(body, &reply); err != nil {
		return nil, fmt.Errorf("host's read reply: %w", err)
	}
	if reply.Error != "" {
		revert, _ := hexutil.Decode(reply.Revert)
		return nil, &common.ContractError{Err: errors.New(reply.Error), Data: revert}
	}
	return hexutil.Decode(reply.Value)
}

// hostRead serves a guest's read on a host: the guest's node must have sent
// it, and it runs as the guest.
func (r *Router) hostRead(agent ethcommon.Address, contract string, from ethcommon.Address, msg wireMessage) (any, error) {
	if msg.Guest == nil || msg.Data == "" {
		return nil, errors.New("read message needs guest and data")
	}
	if err := r.checkGuest(agent, contract, *msg.Guest, from); err != nil {
		return nil, err
	}
	res, err := r.cfg.Execution.Read(agent.Hex(), msg.Guest.Hex(), execution.Record{Contract: contract, To: msg.To, Data: msg.Data})
	if err != nil {
		var ce *common.ContractError
		if errors.As(err, &ce) {
			return map[string]any{"error": err.Error(), "revert": hexutil.Encode(ce.Data)}, nil
		}
		return nil, err
	}
	return map[string]any{"value": res.Value}, nil
}

// Logs reads a page of a guest's contract's logs: a host reads them from its
// copy. Every member's copy has the same records in the same order, so the
// same logs at the same indexes.
func (r *Router) Logs(ctx context.Context, agent, contract string, from uint64, limit int, filter execution.LogFilter) (execution.LogPage, error) {
	addr, err := parseAgent(agent)
	if err != nil {
		return execution.LogPage{}, err
	}
	e, ok, err := r.cfg.Execution.Guest(agent, contract)
	if err != nil {
		return execution.LogPage{}, err
	}
	if !ok {
		return execution.LogPage{}, ErrNotGuest
	}
	body, err := r.toHost(ctx, contract, e, map[string]any{"type": "logs", "guest": addr,
		"from": from, "limit": limit, "filter": filter})
	if err != nil {
		return execution.LogPage{}, err
	}
	var page execution.LogPage
	if err := json.Unmarshal(body, &page); err != nil {
		return execution.LogPage{}, fmt.Errorf("host's logs reply: %w", err)
	}
	return page, nil
}

// hostLogs serves a guest's get_logs on a host: the guest's node must have
// sent it. The logs are the host's copy's, undecoded: the guest's node
// decodes them with the source's ABIs.
func (r *Router) hostLogs(agent ethcommon.Address, contract string, from ethcommon.Address, msg wireMessage) (any, error) {
	if msg.Guest == nil {
		return nil, errors.New("logs message needs guest")
	}
	if err := r.checkGuest(agent, contract, *msg.Guest, from); err != nil {
		return nil, err
	}
	var filter execution.LogFilter
	if msg.Filter != nil {
		filter = *msg.Filter
	}
	return r.cfg.Execution.Logs(agent.Hex(), contract, msg.From, msg.Limit, filter)
}

// checkGuest checks, on a host, that guest is a guest of the contract and
// that from is its node.
func (r *Router) checkGuest(agent ethcommon.Address, contract string, guest, from ethcommon.Address) error {
	if r.Miner(agent, contract) == nil {
		return fmt.Errorf("%w %s", ErrUnknownContract, contract)
	}
	g, ok, err := r.cfg.Execution.GuestOf(agent.Hex(), contract, guest.Hex())
	if err != nil {
		return err
	}
	if !ok {
		return fmt.Errorf("%s is %w", guest.Hex(), ErrNotGuest)
	}
	if g.NodeKey != from {
		return fmt.Errorf("node %s is not the node of guest %s", from.Hex(), guest.Hex())
	}
	return nil
}

// welcomeGuest tells an approved guest's node that it is a guest: it sends
// the contract's members (its hosts) and the deploy record, signed by the
// contract's creator, from which the guest's node knows the contract.
func (r *Router) welcomeGuest(agent ethcommon.Address, contract string, e *minerEntry, record execution.Record, b *identity.JoinBody) {
	cfg := e.miner.Config()
	self, ok := cfg.Member(agent)
	if !ok {
		return
	}
	deploy, err := r.cfg.Execution.DeployRecord(agent.Hex(), contract)
	if err != nil {
		slog.Error("welcome guest", "contract", contract, "err", err)
		return
	}
	_ = e.outbox.Put(request(b.Node, record.Tx.Tx.Agent, contract, map[string]any{"type": "guest_welcome",
		"config": cfg, "sender": self, "record": deploy, "txId": record.HashCode}))
}

// guestWelcome makes the agent a guest of the contract on this node, after
// its join was approved.
func (r *Router) guestWelcome(agent ethcommon.Address, contract string, msg wireMessage) error {
	p, err := r.pending(agent, contract)
	if err != nil {
		return err
	}
	if p == nil {
		// Another host's welcome, after the first one.
		if _, ok, err := r.cfg.Execution.Guest(agent.Hex(), contract); err != nil || !ok {
			return err
		}
		return nil
	}
	if len(msg.Record) == 0 {
		return errors.New("guest_welcome without the deploy record")
	}
	rec, err := execution.DecodeRecord(msg.Record)
	if err != nil {
		return err
	}
	if rec.Tx == nil || rec.Tx.Tx.Kind != identity.KindDeploy {
		return errors.New("guest_welcome: the record is not a deploy")
	}
	if id, err := rec.Tx.Verify(); err != nil || id.Hex() != contract {
		return errors.New("guest_welcome: the deploy is not this contract's")
	}
	version, err := execution.ProtocolVersionOf(rec.Message.Fields)
	if err == nil && !execution.SupportsProtocol(version) {
		err = execution.UnsupportedProtocol(version)
	}
	if err != nil {
		r.retreat(agent, contract, p, p.TxID, "", err.Error())
		return err
	}
	r.noteVersion(contract, version)
	key := minerKey{agent, contract}
	r.mu.Lock()
	if r.syncing[key] {
		r.mu.Unlock()
		return nil // another host's welcome, while the first is checked
	}
	r.syncing[key] = true
	r.mu.Unlock()
	// Compiling the source may take a while: answer the host now.
	go func() {
		defer func() {
			r.mu.Lock()
			delete(r.syncing, key)
			r.mu.Unlock()
		}()
		check, reason := r.checkSource(rec)
		if check == compiler.Mismatch {
			r.retreat(agent, contract, p, p.TxID, check, reason)
			return
		}
		if err := r.cfg.Execution.StoreGuest(agent.Hex(), contract, rec.Message.Fields,
			execution.GuestEntry{Host: p.Host, Hosts: hostsOf(msg.Config)}); err != nil {
			slog.Error("guest welcome", "contract", contract, "err", err)
			r.retreat(agent, contract, p, p.TxID, "", err.Error())
			return
		}
		if err := r.cfg.Execution.SetSourceCheck(agent.Hex(), contract, check, reason); err != nil {
			slog.Error("guest welcome: source check", "contract", contract, "err", err)
		}
		// The approved join is finalized: it joins the agent's frontier.
		if err := r.cfg.Execution.ConfirmOwn(agent.Hex(), ethcommon.HexToHash(p.TxID)); err != nil {
			slog.Error("guest welcome: agent frontier", "contract", contract, "err", err)
		}
		_ = r.deletePending(agent, contract)
		slog.Info("joined contract as a guest", "contract", contract, "agent", agent.Hex(), "source", check)
		r.cfg.Publisher.Publish(agent.Hex(), execution.Reply{Request: p.TxID, Contract: &contract,
			Action: "join_contract", Reply: true, SourceCheck: check, Reason: reason, SourceHash: p.SourceHash.Hex()})
	}()
	return nil
}

// Published sends a reply of a contract to its guests' nodes. Each guest
// hears from the host it joined through, or, if that host has left, from
// the first member.
func (r *Router) Published(agent string, reply execution.Reply) {
	if reply.Contract == nil {
		return
	}
	contract := *reply.Contract
	addr, err := parseAgent(agent)
	if err != nil {
		return
	}
	r.mu.Lock()
	e := r.miners[minerKey{addr, contract}]
	r.mu.Unlock()
	if e == nil {
		return
	}
	guests, err := r.cfg.Execution.Guests(agent, contract)
	if err != nil || len(guests) == 0 {
		return
	}
	cfg := e.miner.Config()
	if len(cfg.Members) == 0 {
		return
	}
	for _, g := range guests {
		host := g.Host
		if !cfg.IsMember(host) {
			host = cfg.Members[0].Agent
		}
		if host != addr {
			continue
		}
		_ = e.outbox.Put(request(g.Node, g.Agent, contract, map[string]any{"type": "event", "reply": reply, "config": cfg}))
	}
}

// guestEvent passes a host's reply to the guest's clients, and keeps the
// guest's list of hosts up to date.
func (r *Router) guestEvent(agent ethcommon.Address, contract string, from ethcommon.Address, msg wireMessage) error {
	e, ok, err := r.cfg.Execution.Guest(agent.Hex(), contract)
	if err != nil {
		return err
	}
	if !ok {
		return ErrNotGuest
	}
	if !slices.ContainsFunc(e.Hosts, func(h execution.Host) bool { return h.NodeKey == from }) {
		return fmt.Errorf("node %s is not a host of contract %s", from.Hex(), contract)
	}
	if msg.Reply == nil {
		return errors.New("event without a reply")
	}
	if msg.Config != nil && len(msg.Config.Members) > 0 {
		if err := r.cfg.Execution.SetHosts(agent.Hex(), contract, hostsOf(msg.Config)); err != nil {
			return err
		}
	}
	reply := *msg.Reply
	reply.Contract = &contract
	// A transaction the guest sent is finalized: it joins the agent's frontier.
	if err := r.cfg.Execution.ConfirmOwn(agent.Hex(), ethcommon.HexToHash(reply.Request)); err != nil {
		return err
	}
	r.cfg.Publisher.Publish(agent.Hex(), reply)
	return nil
}
