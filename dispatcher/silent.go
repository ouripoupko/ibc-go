package dispatcher

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	ethcommon "github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/common/hexutil"

	"github.com/ouripoupko/ibc-go/common"
	"github.com/ouripoupko/ibc-go/execution"
	"github.com/ouripoupko/ibc-go/identity"
)

// What an app asks the node to sign without the user. The app signs its
// request (a signed query) with its key; if the user's consent lets the app
// have this done silently, the node signs the transaction with its own key,
// under the user's grant for exactly this (one function, or deploys, joins or
// leaves of the source), and sends it to consensus. Making the agent's copy
// public, or private, stays on the node, under the consent alone. Otherwise
// the app must send the user to the node's page.

// silentApp checks a silent request's query and returns the app that made it.
func (d *Dispatcher) silentApp(sq *identity.SignedQuery, action, agent, contract string) (caller, error) {
	c, err := d.authorize(sq, action, agent, contract)
	if err != nil {
		return caller{}, err
	}
	if c.app == nil {
		return caller{}, errors.New("the root key signs its own transactions: send a signed transaction")
	}
	return c, nil
}

// nodeSigner signs as this node, under the grant.
func (d *Dispatcher) nodeSigner(cert *identity.Certificate) identity.KeySigner {
	return identity.Secp256k1Signer{Key: d.key, Cert: cert}
}

// silentWrite serves a call an app asks the node to sign.
func (d *Dispatcher) silentWrite(record execution.Record, sq *identity.SignedQuery) (any, error) {
	c, err := d.silentApp(sq, execution.ActionWrite, record.Agent, record.Contract)
	if err != nil {
		return nil, err
	}
	cl, err := d.callOf(sq, c.agent, record.Contract, record.Method)
	if err != nil {
		return nil, err
	}
	if cl.fn == nil {
		return nil, fmt.Errorf("calling function %s %w", hexutil.Encode(cl.data[:4]), errNeedsApproval)
	}
	hash, err := d.sourceHash(c.agent, record.Contract)
	if err != nil {
		return nil, err
	}
	cert := c.app.permission(hash).grant(identity.KindCall, cl.fn.Sig)
	if cert == nil {
		return nil, fmt.Errorf("calling %s %w", cl.fn.Sig, errNeedsApproval)
	}
	raw, err := json.Marshal(identity.CallBody{To: cl.to, Data: cl.data})
	if err != nil {
		return nil, err
	}
	tx, err := d.pointed(identity.Transaction{Contract: record.Contract, Kind: identity.KindCall,
		Agent: ethcommon.HexToAddress(c.agent), Nonce: sq.Query.Nonce, Body: string(raw)})
	if err != nil {
		return nil, err
	}
	stx, err := identity.SignTx(tx, d.nodeSigner(cert))
	if err != nil {
		return nil, err
	}
	return d.consensus.SubmitTx(record.Agent, stx)
}

// deployRequest is what an app sends to deploy silently: as for the approval
// page's deploy, the source and the constructor's values; the node compiles.
type deployRequest struct {
	Source      identity.Sources `json:"source"`
	Contract    string           `json:"contract"` // "Name" or "path:Name"; empty if the source has one deployable contract
	Name        string           `json:"name"`
	Constructor map[string]any   `json:"constructor"`
	Protocol    string           `json:"protocol"`
	// Public makes the agent's copy public, once live; unset or false, it
	// stays private. Public needs the consent's public.
	Public *bool `json:"public"`
}

// publicChoice decides whether a new copy is public: private unless the app
// asks for it public, which needs the consent's public.
func publicChoice(consent bool, proposed *bool) (bool, error) {
	if proposed == nil || !*proposed {
		return false, nil
	}
	if !consent {
		return false, fmt.Errorf("making your copy public %w", errNeedsApproval)
	}
	return true, nil
}

// silentDeploy serves a deploy an app asks the node to sign. Once the
// contract is live, the node makes the agent's copy public if the app asked.
func (d *Dispatcher) silentDeploy(ctx context.Context, record execution.Record, sq *identity.SignedQuery) (any, error) {
	c, err := d.silentApp(sq, execution.ActionDeployContract, record.Agent, "")
	if err != nil {
		return nil, err
	}
	var req deployRequest
	if err := execution.DecodeJSON([]byte(sq.Query.Body), &req); err != nil || len(req.Source) == 0 {
		return nil, errors.New("deploy_contract: the query's body needs {source, contract, name, constructor, protocol}")
	}
	if err := req.Source.Validate(); err != nil {
		return nil, err
	}
	p := c.app.permission(identity.SourceHash(req.Source))
	cert := p.grant(identity.KindDeploy, "")
	if cert == nil {
		return nil, fmt.Errorf("deploying this source %w", errNeedsApproval)
	}
	public, err := publicChoice(p.Public, req.Public)
	if err != nil {
		return nil, err
	}
	if d.compiler == nil {
		return nil, errors.New("this node cannot compile Solidity")
	}
	res, err := d.compiler.Compile(ctx, req.Source, req.Contract)
	if err != nil {
		return nil, err
	}
	args, err := constructorArgs(res.ABIs[res.Contract], req.Constructor)
	if err != nil {
		return nil, err
	}
	compilerInfo, err := json.Marshal(res.Compiler)
	if err != nil {
		return nil, err
	}
	node, err := d.navigator.AgentNode(c.agent)
	if err != nil {
		return nil, err
	}
	name := req.Name
	if name == "" {
		name = res.Contract
	}
	raw, err := json.Marshal(identity.DeployBody{Name: name, Protocol: req.Protocol,
		ProtocolVersion: execution.ProtocolVersion, Node: node, NodeKey: d.nodeKey,
		Source: req.Source, Compiler: compilerInfo, Contract: res.Contract, Code: res.Code, Args: args, ABIs: res.ABIs,
		Membership: res.Membership})
	if err != nil {
		return nil, err
	}
	tx, err := d.pointed(identity.Transaction{Kind: identity.KindDeploy, Agent: ethcommon.HexToAddress(c.agent),
		Nonce: sq.Query.Nonce, Body: string(raw)})
	if err != nil {
		return nil, err
	}
	stx, err := identity.SignTx(tx, d.nodeSigner(cert))
	if err != nil {
		return nil, err
	}
	if public {
		id, err := stx.Tx.Hash()
		if err != nil {
			return nil, err
		}
		d.publishWhenLive(c.agent, id.Hex())
	}
	return d.consensus.SubmitTx(record.Agent, stx)
}

// constructorArgs ABI-encodes the constructor's values, from the contract's
// ABI; none if it has no constructor.
func constructorArgs(abi json.RawMessage, values map[string]any) (hexutil.Bytes, error) {
	var items []json.RawMessage
	if err := json.Unmarshal(abi, &items); err != nil {
		return nil, fmt.Errorf("the contract's ABI: %w", err)
	}
	if values == nil {
		values = map[string]any{}
	}
	for _, item := range items {
		var head struct {
			Type string `json:"type"`
		}
		if json.Unmarshal(item, &head) == nil && head.Type == "constructor" {
			return common.EncodeItem(item, values)
		}
	}
	if len(values) > 0 {
		return nil, errors.New("the contract has no constructor: it takes no arguments")
	}
	return nil, nil
}

// publishWhenLive makes the agent's copy of a contract public once the
// contract's deploy is applied (the app asked for it, and the agent's
// consent lets it). It gives
// up when the node stops, or after a while.
func (d *Dispatcher) publishWhenLive(agent, contract string) {
	events, cancel := d.broker.Subscribe([]Scope{{Agent: agent, Contract: contract}})
	go func() {
		defer cancel()
		timeout := time.NewTimer(10 * time.Minute)
		defer timeout.Stop()
		for {
			select {
			case ev, ok := <-events:
				if !ok {
					return
				}
				if ev.Action != execution.ActionDeployContract {
					continue
				}
				if ev.Reply.Reply == true {
					_ = d.navigator.SetPublic(agent, contract, true, uint64(time.Now().UnixMilli()))
				}
				return
			case <-timeout.C:
				return
			case <-d.done:
				return
			}
		}
	}()
}

// joinRequest is what an app sends to join silently: the contract (in the
// URL), the hash of the source the app expects it to be of, and the member
// to join through. The members refuse the join if the contract's source is
// another.
type joinRequest struct {
	SourceHash ethcommon.Hash `json:"sourceHash"`
	Partner    struct {
		Address string `json:"address"`
		Agent   string `json:"agent"`
	} `json:"partner"`
	Guest   bool  `json:"guest"`
	Profile any   `json:"profile,omitempty"`
	Public  *bool `json:"public"` // as for a deploy
}

// silentJoin serves a join an app asks the node to sign. Once joined, the
// node makes the agent's copy public if the app asked.
func (d *Dispatcher) silentJoin(ctx context.Context, record execution.Record, sq *identity.SignedQuery) (any, error) {
	if record.Contract == "" {
		return nil, errors.New("join_contract: the contract goes in the URL")
	}
	c, err := d.silentApp(sq, actionJoinContract, record.Agent, record.Contract)
	if err != nil {
		return nil, err
	}
	var req joinRequest
	if err := json.Unmarshal([]byte(sq.Query.Body), &req); err != nil {
		return nil, fmt.Errorf("join_contract: %w", err)
	}
	if req.SourceHash == (ethcommon.Hash{}) || req.Partner.Address == "" || !ethcommon.IsHexAddress(req.Partner.Agent) {
		return nil, errors.New("join_contract: the query's body needs {sourceHash, partner: {address, agent}}")
	}
	p := c.app.permission(req.SourceHash)
	cert := p.grant(identity.KindJoin, "")
	if cert == nil {
		return nil, fmt.Errorf("joining a contract of this source %w", errNeedsApproval)
	}
	public := false
	if !req.Guest { // a guest keeps no copy to make public
		if public, err = publicChoice(p.Public, req.Public); err != nil {
			return nil, err
		}
	}
	if have, err := d.navigator.ContractExists(record.Agent, record.Contract); err != nil || have {
		return nil, err // null: this agent already has the contract
	}
	node, err := d.navigator.AgentNode(c.agent)
	if err != nil {
		return nil, err
	}
	jb := identity.JoinBody{Node: node, NodeKey: d.nodeKey, Profile: req.Profile, SourceHash: req.SourceHash}
	if req.Guest {
		jb.Guest, jb.Host = true, ethcommon.HexToAddress(req.Partner.Agent)
	}
	raw, err := json.Marshal(jb)
	if err != nil {
		return nil, err
	}
	agent := ethcommon.HexToAddress(c.agent)
	tx, err := d.pointed(identity.Transaction{Contract: record.Contract, Kind: identity.KindJoin, Agent: agent,
		Nonce: sq.Query.Nonce, Body: string(raw)})
	if err != nil {
		return nil, err
	}
	stx, err := identity.SignTx(tx, d.nodeSigner(cert))
	if err != nil {
		return nil, err
	}
	// The agent's choice to make its copy public comes from its consent here,
	// not from a publish its root signed: the router only keeps it until the
	// contract is joined, and never checks its signature.
	var publish *identity.SignedPublish
	if public {
		publish = &identity.SignedPublish{Publish: identity.Publish{Agent: agent, Contract: record.Contract, Public: true,
			Time: uint64(time.Now().UnixMilli()), Nonce: sq.Query.Nonce}}
	}
	return d.consensus.RelayJoin(ctx, record.Agent, stx, req.Partner.Address, req.Partner.Agent, publish)
}

// silentLeave serves a leave an app asks the node to sign: the agent leaves
// the contract (no one removes another). The query's body is empty, or {}.
func (d *Dispatcher) silentLeave(record execution.Record, sq *identity.SignedQuery) (any, error) {
	if record.Contract == "" {
		return nil, errors.New("leave_contract: the contract goes in the URL")
	}
	c, err := d.silentApp(sq, actionLeaveContract, record.Agent, record.Contract)
	if err != nil {
		return nil, err
	}
	hash, err := d.sourceHash(c.agent, record.Contract)
	if err != nil {
		return nil, err
	}
	cert := c.app.permission(hash).grant(identity.KindLeave, "")
	if cert == nil {
		return nil, fmt.Errorf("leaving this contract %w", errNeedsApproval)
	}
	tx, err := d.pointed(identity.Transaction{Contract: record.Contract, Kind: identity.KindLeave,
		Agent: ethcommon.HexToAddress(c.agent), Nonce: sq.Query.Nonce, Body: "{}"})
	if err != nil {
		return nil, err
	}
	stx, err := identity.SignTx(tx, d.nodeSigner(cert))
	if err != nil {
		return nil, err
	}
	return d.consensus.SubmitTx(record.Agent, stx)
}

// silentSetPublic serves an app's request to make the agent's copy of a
// contract public, or private again: {"public": true}. It stays on the node,
// under the consent alone (partners never see it).
func (d *Dispatcher) silentSetPublic(record execution.Record, sq *identity.SignedQuery) (any, error) {
	if record.Contract == "" {
		return nil, errors.New("set_public: the contract goes in the URL")
	}
	c, err := d.silentApp(sq, actionSetPublic, record.Agent, record.Contract)
	if err != nil {
		return nil, err
	}
	var req struct {
		Public *bool `json:"public"`
	}
	if err := json.Unmarshal([]byte(sq.Query.Body), &req); err != nil || req.Public == nil {
		return nil, errors.New(`set_public: the query's body is {"public": true} or {"public": false}`)
	}
	hash, err := d.sourceHash(c.agent, record.Contract)
	if err != nil {
		return nil, err
	}
	if !c.app.permission(hash).Public {
		if *req.Public {
			return nil, fmt.Errorf("making your copy public %w", errNeedsApproval)
		}
		return nil, fmt.Errorf("making your copy private %w", errNeedsApproval)
	}
	err = d.navigator.SetPublic(c.agent, record.Contract, *req.Public, uint64(time.Now().UnixMilli()))
	if errors.Is(err, execution.ErrUnknownContract) {
		return nil, fmt.Errorf("agent %s has no contract %s", c.agent, record.Contract)
	}
	if err != nil {
		return nil, err
	}
	return *req.Public, nil
}
