// Package execution runs contracts: ContractExecution applies a contract's
// ordered records to its EVM state, and the Navigator gives each contract
// its own goroutine, fed from the contract's ledger.
package execution

import (
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	ethcommon "github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/ethdb"

	"github.com/ouripoupko/ibc-go/common"
	"github.com/ouripoupko/ibc-go/identity"
)

// PartnersCollection is the name of the contract document's partners
// sub-collection.
const PartnersCollection = "pda_partners"

// ErrAlreadyCreated is returned by Create for a contract that already has
// its deploy record applied.
var ErrAlreadyCreated = errors.New("contract already created")

// ErrGrantDoesNotApply is the outcome of a call the agent's node signed under
// a grant that does not fit this contract: made for another code, or for a
// node that is no longer the agent's node here. The call is recorded and
// changes nothing.
var ErrGrantDoesNotApply = errors.New("the node's grant does not apply")

// ErrNotPartner is the outcome of a call from an agent that is neither a
// partner nor a guest of the contract. The call is recorded and changes
// nothing.
var ErrNotPartner = errors.New("not a partner or guest of this contract")

// Partner roles, in the partners collection.
const (
	RolePartner = "partner"
	RoleGuest   = "guest"
)

// Ledger is a contract's ordered list of records.
type Ledger interface {
	// Log appends a record.
	Log(record Record) error
	// Records calls fn for every record with index >= from (1-based), in order.
	Records(from uint64, fn func(index uint64, record Record) error) error
}

// LogStore keeps the logs of applied records, by ledger index. A Ledger that
// is also a LogStore keeps the logs of its contract.
type LogStore interface {
	PutLogs(index uint64, logs []common.Log) error
}

// KeyLogsFrom is the contract document's first ledger index whose logs this
// node kept: 1, or for a contract applied before the node kept logs, the
// first record it applied after.
const KeyLogsFrom = "logs_from"

// ChainLedger is a Ledger stored in the node's database.
type ChainLedger struct {
	Ledger *common.ContractLedger
}

func (l ChainLedger) Log(record Record) error {
	raw, err := json.Marshal(record)
	if err != nil {
		return err
	}
	_, err = l.Ledger.Append(raw)
	return err
}

func (l ChainLedger) PutLogs(index uint64, logs []common.Log) error {
	return l.Ledger.PutLogs(index, logs)
}

func (l ChainLedger) Records(from uint64, fn func(uint64, Record) error) error {
	return l.Ledger.Records(from, func(index uint64, raw json.RawMessage) error {
		record, err := DecodeRecord(raw)
		if err != nil {
			return fmt.Errorf("ledger record %d: %w", index, err)
		}
		return fn(index, record)
	})
}

// ContractExecution is one contract instance on this agent.
//
// The contract's block number is its cursor: the index of the last ledger
// record applied. Every logged record is applied exactly once and advances
// it by one, whatever the outcome, so Replay knows where to resume.
type ContractExecution struct {
	contractDoc common.Document
	hashCode    string
	me          string
	ledger      Ledger
	partnersDB  common.Collection
	state       *common.State
	source      ethcommon.Hash // the source's hash, once read (dag.go)
	logs        []common.Log   // the logs of the record being applied
}

// NewContractExecution creates the execution of contract hashCode for agent
// me. Its EVM state lives in db, in the contract's own key range.
func NewContractExecution(contractDoc common.Document, hashCode, me string, db ethdb.Database, ledger Ledger) *ContractExecution {
	partnersDB := contractDoc.GetSubCollection(PartnersCollection)
	c := &ContractExecution{
		contractDoc: contractDoc,
		hashCode:    hashCode,
		me:          me,
		ledger:      ledger,
		partnersDB:  partnersDB,
		state:       common.NewState(contractDoc, partnersDB, common.ContractDatabase(db, me, hashCode)),
	}
	store, _ := ledger.(LogStore)
	c.state.SetLogSink(func(index uint64, logs []common.Log) error {
		c.logs = logs
		if store == nil {
			return nil
		}
		return store.PutLogs(index, logs)
	})
	return c
}

// State returns the contract's state.
func (c *ContractExecution) State() *common.State { return c.state }

// Create logs and applies the record that created the contract.
func (c *ContractExecution) Create(record Record) (bool, error) {
	cursor, err := c.cursor()
	if err != nil {
		return false, err
	}
	if cursor > 0 {
		return false, ErrAlreadyCreated
	}
	if err := c.ledger.Log(record); err != nil {
		return false, err
	}
	return c.create(record)
}

func (c *ContractExecution) create(record Record) (bool, error) {
	if err := c.contractDoc.Update(map[string]any{
		"id":                c.hashCode,
		common.KeyTimestamp: record.Timestamp,
		KeyLogsFrom:         uint64(1),
	}); err != nil {
		return false, err
	}
	if err := c.Run(); err != nil {
		return false, err
	}
	fields, err := c.contractDoc.Fields()
	if err != nil {
		return false, err
	}
	address, _ := fields[common.KeyAddress].(string)
	pid, _ := fields[common.KeyPID].(string)
	if err := c.Connect(address, pid, fields[common.KeyProfile], fields["nodeKey"]); err != nil {
		return false, err
	}
	return true, nil
}

// Run deploys the contract, or reopens its state if it is already deployed.
// For a contract whose deployment failed it returns the stored failure.
func (c *ContractExecution) Run() error {
	fields, err := c.contractDoc.Fields()
	if err != nil {
		return err
	}
	pid, _ := fields[common.KeyPID].(string)
	timestamp, _ := fields[common.KeyTimestamp].(string)
	return c.state.Run(pid, timestamp)
}

// Connect adds a partner to the contract's partners collection.
func (c *ContractExecution) Connect(address, pid string, profile, nodeKey any) error {
	return c.partnersDB.Document(pid).Update(map[string]any{"address": address, "profile": profile,
		"nodeKey": nodeKey, "role": RolePartner})
}

// connectGuest adds a guest to the contract's partners collection.
func (c *ContractExecution) connectGuest(pid string, b *identity.JoinBody) error {
	return c.partnersDB.Document(pid).Update(map[string]any{"address": b.Node, "profile": b.Profile,
		"nodeKey": b.NodeKey.Hex(), "role": RoleGuest, "host": b.Host.Hex()})
}

// Call executes the record's call. With shouldLog the record is logged and
// executed as a write transaction; without it the call is read-only
// (eth_call) and changes nothing. A failing call returns a
// *common.ContractError, whose Error() is the reply.
func (c *ContractExecution) Call(record Record, shouldLog bool) (common.Result, error) {
	to, data, err := record.Call()
	if err != nil {
		return common.Result{}, &common.ContractError{Err: err}
	}
	if !shouldLog {
		return c.state.View(record.Agent, to, data, record.Timestamp)
	}
	if !c.state.Ready() {
		return common.Result{}, common.ErrNotRunning
	}
	if err := c.ledger.Log(record); err != nil {
		return common.Result{}, err
	}
	return c.state.Call(record.Agent, to, data, record.Timestamp)
}

// Outcome is the result of applying one ledger record.
type Outcome struct {
	Index  uint64
	Record Record
	// Value is the reply: true for a deploy, the decision for a membership
	// change, the decoded return value for a write.
	Value  any
	Result common.Result
	// Err is a deterministic failure (every partner gets the same one).
	Err error
	// Decision is set for a membership change: whether it was approved.
	Decision *bool
	// Logs are what the contract emitted, if the record succeeded.
	Logs []common.Log
}

// Replay applies, in order, every ledger record after the cursor, calling
// fn with each outcome. It stops at the first infrastructure error, leaving
// that record to be applied by a later Replay. It applies nothing of a
// contract whose protocol version this node does not run.
func (c *ContractExecution) Replay(fn func(Outcome)) error {
	fields, err := c.contractDoc.Fields()
	if err != nil {
		return err
	}
	if err := checkProtocol(fields); err != nil {
		return err
	}
	cursor, err := c.cursor()
	if err != nil {
		return err
	}
	if cursor > 0 && !c.state.Ready() {
		if err := c.Run(); err != nil && !isDeterministic(err) {
			return err
		}
	}
	if cursor > 0 {
		// A contract this node applied before it kept logs: they are kept
		// from the next record.
		fields, err := c.contractDoc.Fields()
		if err != nil {
			return err
		}
		if fields[KeyLogsFrom] == nil {
			if err := c.contractDoc.Update(map[string]any{KeyLogsFrom: cursor + 1}); err != nil {
				return err
			}
		}
	}
	return c.ledger.Records(cursor+1, func(index uint64, record Record) error {
		out, err := c.apply(index, record)
		if err != nil {
			return fmt.Errorf("apply ledger record %d: %w", index, err)
		}
		out.Logs = c.logs
		if fn != nil {
			fn(out)
		}
		return nil
	})
}

// apply executes one logged record. It returns an error only for
// infrastructure failures; deterministic failures go in Outcome.Err.
func (c *ContractExecution) apply(index uint64, record Record) (Outcome, error) {
	out := Outcome{Index: index, Record: record}
	c.logs = nil // the log sink sets them, if the record emits some
	// The transaction's place in the DAG: partners refuse pointers and
	// layers that do not fit the contract (dag.go).
	var invalid error
	if record.Tx != nil && !(record.Action == ActionDeployContract && index == 1) {
		var err error
		if invalid, err = c.checkLayers(record); err != nil {
			return out, err
		}
	}
	if err := c.track(index, record, invalid == nil); err != nil {
		return out, err
	}
	var err error
	switch record.Action {
	case ActionDeployContract:
		if index != 1 {
			out.Result, err = c.state.Advance()
			out.Err = fmt.Errorf("deploy_contract at ledger index %d: %w", index, ErrAlreadyCreated)
			break
		}
		out.Value, err = c.create(record)
	case ActionWrite:
		// A transaction from consensus must come from a partner or a guest.
		if known, kerr := c.partnersDB.Has(record.Agent); kerr != nil {
			return out, kerr
		} else if !known && record.Tx != nil {
			out.Result, err = c.state.Advance()
			out.Err = fmt.Errorf("%s: %w", record.Agent, ErrNotPartner)
			break
		}
		if invalid != nil {
			out.Result, err = c.state.Advance()
			out.Err = invalid
			break
		}
		if record.Tx != nil {
			if g := record.Tx.Grant(); g != nil {
				// Signed by the agent's node: the grant must be for this code
				// and for the agent's current node here.
				if gerr := c.checkGrant(record.Agent, g); gerr != nil {
					out.Result, err = c.state.Advance()
					out.Err = gerr
					break
				}
			}
		}
		to, data, cerr := record.Call()
		if cerr != nil {
			out.Result, err = c.state.Advance()
			out.Err = &common.ContractError{Err: cerr}
			break
		}
		out.Result, err = c.state.Call(record.Agent, to, data, record.Timestamp)
		out.Value = out.Result.Value
	case ActionJoin, ActionLeave, ActionRotateKey, ActionUpdateAddress:
		var approved bool
		approved, out.Result, err = c.decide(record, invalid)
		if err == nil {
			out.Decision = &approved
			out.Value = approved
			// Where the change left the contract: members tell a new node,
			// which checks the history it receives against it.
			root := out.Result.StateRoot
			if root == (ethcommon.Hash{}) {
				root = c.state.Root()
			}
			err = c.contractDoc.Update(map[string]any{KeyChangePrefix + record.HashCode: changePoint{Index: index, StateRoot: root.Hex()}})
		}
	default:
		out.Result, err = c.state.Advance()
		out.Err = fmt.Errorf("unknown action %q", record.Action)
	}
	if err != nil {
		if !isDeterministic(err) {
			return out, err
		}
		out.Err = err
	}
	if out.Result == (common.Result{}) {
		out.Result = common.Result{StateRoot: c.state.Root(), BlockNumber: c.state.BlockNumber()}
	}
	return out, nil
}

// checkGrant checks a node's grant against the contract: the grant's source
// hash must be the contract's, and its node the agent's node in this
// contract (so a grant stops working when the agent moves to another node).
func (c *ContractExecution) checkGrant(agent string, g *identity.Grant) error {
	fields, err := c.contractDoc.Fields()
	if err != nil {
		return err
	}
	if source, err := SourcesOf(fields); err != nil || identity.SourceHash(source) != g.SourceHash {
		return fmt.Errorf("%w: it is for another source", ErrGrantDoesNotApply)
	}
	partner, err := c.partnersDB.Document(agent).Fields()
	if err != nil {
		return err
	}
	if nodeKey, _ := partner["nodeKey"].(string); !strings.EqualFold(nodeKey, g.NodeKey.Hex()) {
		return fmt.Errorf("%w: it is for another node", ErrGrantDoesNotApply)
	}
	return nil
}

// decide applies a membership change (§10 of docs/consensus.md). The root
// contract decides the changes whose membership function it defines (the
// deploy lists them); the others get the defaults:
//   - any change whose pointers or layers do not fit the contract (invalid,
//     see dag.go) is refused;
//   - any join whose source hash is not the hash of the contract's source is
//     refused: the joiner read another source than the contract's;
//   - join: approve_partner(joiner), called as the joiner; by default,
//     approved;
//   - a guest's join: approve_guest(joiner), called as the joiner; by
//     default, refused;
//   - leave (the agent's own: no one removes another): approved, unless
//     the agent's node signed it under a grant that does not fit the
//     contract (checkGrant);
//   - rotate_key: approved.
//   - update_address: approved for a member or a guest of the contract (it
//     changes only the URL of the agent's node); refused for anyone else.
//
// The decision is stored with the cursor, and the partners collection is
// updated after it.
func (c *ContractExecution) decide(record Record, invalid error) (bool, common.Result, error) {
	if record.Tx == nil {
		return false, common.Result{}, fmt.Errorf("%s record without its transaction", record.Action)
	}
	body, err := record.Tx.Tx.ParseBody()
	if err != nil {
		return false, common.Result{}, err
	}
	agent := record.Tx.Tx.Agent
	id := record.HashCode
	if invalid != nil {
		// Pointers or layers that do not fit the contract (dag.go): refused.
		return c.state.Decide(agent.Hex(), "", agent, record.Timestamp, id, false)
	}
	var approved bool
	var res common.Result
	switch b := body.(type) {
	case *identity.JoinBody:
		fields, ferr := c.contractDoc.Fields()
		if ferr != nil {
			return false, common.Result{}, ferr
		}
		if source, serr := SourcesOf(fields); serr != nil || identity.SourceHash(source) != b.SourceHash {
			approved, res, err = c.state.Decide(agent.Hex(), "", agent, record.Timestamp, id, false)
			break
		}
		if b.Guest {
			approved, res, err = c.state.Decide(agent.Hex(), identity.ApproveGuest, agent, record.Timestamp, id, false)
			if err == nil && approved {
				err = c.connectGuest(agent.Hex(), b)
			}
			break
		}
		approved, res, err = c.state.Decide(agent.Hex(), identity.ApprovePartner, agent, record.Timestamp, id, true)
		if err == nil && approved {
			err = c.Connect(b.Node, agent.Hex(), b.Profile, b.NodeKey.Hex())
		}
	case *identity.LeaveBody:
		if b.Member != (ethcommon.Address{}) && b.Member != agent {
			// No one removes another (consensus refuses it before this).
			approved, res, err = c.state.Decide(agent.Hex(), "", agent, record.Timestamp, id, false)
			break
		}
		if g := record.Tx.Grant(); g != nil {
			// Signed by the agent's node: the grant must be for this code
			// and for the agent's current node here, as for a call.
			if c.checkGrant(agent.Hex(), g) != nil {
				approved, res, err = c.state.Decide(agent.Hex(), "", agent, record.Timestamp, id, false)
				break
			}
		}
		approved, res, err = c.state.Decide(agent.Hex(), "", agent, record.Timestamp, id, true)
		if err == nil && approved {
			err = c.partnersDB.Delete(agent.Hex())
		}
	case *identity.RotateKeyBody:
		approved, res, err = c.state.Decide(agent.Hex(), "", agent, record.Timestamp, id, true)
		if err == nil && approved {
			err = c.partnersDB.Document(agent.Hex()).Update(map[string]any{"address": b.Node, "nodeKey": b.NodeKey.Hex()})
		}
	case *identity.UpdateAddressBody:
		// Only an agent the contract knows: a stranger's update must not
		// create a partner.
		known, herr := c.partnersDB.Has(agent.Hex())
		if herr != nil {
			return false, common.Result{}, herr
		}
		approved, res, err = c.state.Decide(agent.Hex(), "", agent, record.Timestamp, id, known)
		if err == nil && approved {
			err = c.partnersDB.Document(agent.Hex()).Update(map[string]any{"address": b.Node})
		}
	default:
		return false, common.Result{}, fmt.Errorf("%s record with a %T body", record.Action, body)
	}
	return approved, res, err
}

// Decision returns the stored decision on a membership change.
func Decision(doc common.Document, id string) (approved, known bool, err error) {
	fields, err := doc.Fields()
	if err != nil {
		return false, false, err
	}
	v, ok := fields[common.KeyDecisionPrefix+id]
	if !ok {
		return false, false, nil
	}
	approved, _ = v.(bool)
	return approved, true, nil
}

// cursor returns the index of the last applied ledger record.
func (c *ContractExecution) cursor() (uint64, error) {
	return readCursor(c.contractDoc)
}

// readCursor reads a contract document's cursor (its block number).
func readCursor(doc common.Document) (uint64, error) {
	fields, err := doc.Fields()
	if err != nil {
		return 0, err
	}
	switch v := fields[common.KeyBlockNumber].(type) {
	case nil:
		return 0, nil
	case uint64:
		return v, nil
	case json.Number:
		n, err := v.Int64()
		if err != nil || n < 0 {
			return 0, fmt.Errorf("contract document: invalid %s %v", common.KeyBlockNumber, v)
		}
		return uint64(n), nil
	default:
		return 0, fmt.Errorf("contract document: invalid %s %v", common.KeyBlockNumber, v)
	}
}

// isDeterministic reports whether err is an outcome every partner shares,
// as opposed to a local infrastructure failure.
func isDeterministic(err error) bool {
	var ce *common.ContractError
	return errors.As(err, &ce)
}
