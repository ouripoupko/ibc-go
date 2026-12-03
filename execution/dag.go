package execution

import (
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"

	ethcommon "github.com/ethereum/go-ethereum/common"

	"github.com/ouripoupko/ibc-go/common"
	"github.com/ouripoupko/ibc-go/identity"
)

// The DAG of transactions (the ssDA paper's personal ledger, docs/keys.md):
// every transaction points to the agent's finalized transactions and to the
// contract's that no finalized transaction pointed to when it was signed: the
// agent's frontier and the contract's.
//
// Each copy of a contract keeps its records by id and its frontier, both
// built from the ordered records alone, so every partner has the same and
// checks a transaction's pointers the same way. The agent's frontier spans
// the agent's contracts: only the agent's node keeps it.

// RecordsCollection is the name of the contract document's sub-collection of
// its records, by id: each record's agent and ledger index.
const RecordsCollection = "records"

// KeyFrontier is the contract document's field that holds the contract's
// frontier: the ids of its records that no valid record points to.
const KeyFrontier = "frontier"

// ErrBadPointers is the outcome of a transaction whose layers or pointers do
// not fit the contract: a contract pointer that is not a record of the
// contract, an agent pointer to another agent's record of the contract, or a
// source hash that is not the contract's. The transaction is recorded and
// changes nothing (a membership change is refused).
var ErrBadPointers = errors.New("the transaction's pointers or layers do not fit the contract")

// checkLayers checks a transaction's pointers and source hash against the
// contract. The first error is the outcome (deterministic); the second is an
// infrastructure failure.
func (c *ContractExecution) checkLayers(record Record) (error, error) {
	tx := record.Tx.Tx
	if tx.Kind == identity.KindDeploy {
		return nil, nil // checked with the transaction's signature: its contract has no records yet
	}
	source, err := c.sourceHash()
	if err != nil {
		return nil, err
	}
	if tx.SourceHash != source {
		return fmt.Errorf("%w: its source hash is another contract's", ErrBadPointers), nil
	}
	for _, p := range tx.ContractPointers {
		if _, ok, err := c.recordAgent(p); err != nil {
			return nil, err
		} else if !ok {
			return fmt.Errorf("%w: contract pointer %s is not a record of the contract", ErrBadPointers, p.Hex()), nil
		}
	}
	for _, p := range tx.AgentPointers {
		// A pointer to a record of another contract cannot be checked here.
		if agent, ok, err := c.recordAgent(p); err != nil {
			return nil, err
		} else if ok && !strings.EqualFold(agent, tx.Agent.Hex()) {
			return fmt.Errorf("%w: agent pointer %s is another agent's record", ErrBadPointers, p.Hex()), nil
		}
	}
	return nil, nil
}

// sourceHash returns the hash of the contract's source.
func (c *ContractExecution) sourceHash() (ethcommon.Hash, error) {
	if c.source != (ethcommon.Hash{}) {
		return c.source, nil
	}
	fields, err := c.contractDoc.Fields()
	if err != nil {
		return ethcommon.Hash{}, err
	}
	source, err := SourcesOf(fields)
	if err != nil {
		return ethcommon.Hash{}, fmt.Errorf("contract %s: %w", c.hashCode, err)
	}
	c.source = identity.SourceHash(source)
	return c.source, nil
}

// recordAgent returns the agent of the contract's record id, and false if
// the contract has no such record (yet).
func (c *ContractExecution) recordAgent(id ethcommon.Hash) (string, bool, error) {
	doc := c.contractDoc.GetSubCollection(RecordsCollection).Document(id.Hex())
	fields, err := doc.Fields()
	if err != nil || len(fields) == 0 {
		return "", false, err
	}
	agent, _ := fields["agent"].(string)
	return agent, true, nil
}

// track adds a record to the contract's records and frontier, before the
// record is applied. A valid record also takes the records it points to out
// of the frontier. Both steps can be repeated: a record applied again after a
// crash changes nothing more.
func (c *ContractExecution) track(index uint64, record Record, valid bool) error {
	if record.HashCode == "" {
		return nil
	}
	id := ethcommon.HexToHash(record.HashCode)
	if err := c.contractDoc.GetSubCollection(RecordsCollection).Document(id.Hex()).Update(
		map[string]any{"agent": record.Agent, "index": index}); err != nil {
		return err
	}
	frontier, err := frontierOf(c.contractDoc)
	if err != nil {
		return err
	}
	if valid && record.Tx != nil {
		frontier = slices.DeleteFunc(frontier, func(h ethcommon.Hash) bool {
			return slices.Contains(record.Tx.Tx.ContractPointers, h)
		})
	}
	if !slices.Contains(frontier, id) {
		frontier = append(frontier, id)
	}
	return c.contractDoc.Update(map[string]any{KeyFrontier: hexList(frontier)})
}

// frontierOf reads a frontier field.
func frontierOf(doc common.Document) ([]ethcommon.Hash, error) {
	fields, err := doc.Fields()
	if err != nil {
		return nil, err
	}
	return hashesOf(fields[KeyFrontier])
}

func hashesOf(v any) ([]ethcommon.Hash, error) {
	if v == nil {
		return nil, nil
	}
	raw, err := json.Marshal(v)
	if err != nil {
		return nil, err
	}
	var hs []ethcommon.Hash
	if err := json.Unmarshal(raw, &hs); err != nil {
		return nil, fmt.Errorf("frontier: %w", err)
	}
	return hs, nil
}

func hexList(hs []ethcommon.Hash) []string {
	out := make([]string, len(hs))
	for i, h := range hs {
		out[i] = h.Hex()
	}
	return out
}

// The agent's frontier, on the agent's node: the agent's finalized
// transactions, in every contract it has here, that none of its finalized
// transactions points to. Covered holds every id that one points to, so that
// a record that arrives again, or after the one that points to it, does not
// come back.
const (
	frontiersCollection = "agent_frontiers"
	coveredCollection   = "covered"
	pendingCollection   = "pending"
)

// ContractFrontier returns the frontier of agent's copy of a contract, and
// nil if the agent has no copy.
func (n *Navigator) ContractFrontier(agent, contract string) ([]ethcommon.Hash, error) {
	return frontierOf(n.contracts(agent).Document(contract))
}

// AgentFrontier returns the agent's frontier on this node.
func (n *Navigator) AgentFrontier(agent string) ([]ethcommon.Hash, error) {
	n.frontierMu.Lock()
	defer n.frontierMu.Unlock()
	return frontierOf(n.frontiers.Document(agent))
}

// finalized adds one of agent's finalized transactions to its frontier, and
// takes out the transactions it points to.
func (n *Navigator) finalized(agent string, id ethcommon.Hash, pointers []ethcommon.Hash) error {
	n.frontierMu.Lock()
	defer n.frontierMu.Unlock()
	doc := n.frontiers.Document(agent)
	covered := doc.GetSubCollection(coveredCollection)
	for _, p := range pointers {
		if err := covered.Document(p.Hex()).Update(map[string]any{"by": id.Hex()}); err != nil {
			return err
		}
	}
	frontier, err := frontierOf(doc)
	if err != nil {
		return err
	}
	frontier = slices.DeleteFunc(frontier, func(h ethcommon.Hash) bool { return slices.Contains(pointers, h) })
	if done, err := covered.Has(id.Hex()); err != nil {
		return err
	} else if !done && !slices.Contains(frontier, id) {
		frontier = append(frontier, id)
	}
	return doc.Update(map[string]any{KeyFrontier: hexList(frontier)})
}

// ownRecord adds a record that consensus finalized to the agent's frontier
// if it is the agent's own transaction.
func (n *Navigator) ownRecord(agent string, record Record) error {
	if record.Tx == nil || !strings.EqualFold(record.Tx.Tx.Agent.Hex(), agent) || record.HashCode == "" {
		return nil
	}
	return n.finalized(agent, ethcommon.HexToHash(record.HashCode), record.Tx.Tx.AgentPointers)
}

// ExpectOwn keeps a guest's transaction, sent to a host, until the host
// reports it finalized (ConfirmOwn): a guest keeps no ledger of the contract.
func (n *Navigator) ExpectOwn(agent string, stx identity.SignedTx) error {
	id, err := stx.Tx.Hash()
	if err != nil {
		return err
	}
	n.frontierMu.Lock()
	defer n.frontierMu.Unlock()
	return n.frontiers.Document(agent).GetSubCollection(pendingCollection).Document(id.Hex()).Update(
		map[string]any{"pointers": hexList(stx.Tx.AgentPointers)})
}

// ConfirmOwn adds a guest's transaction that a host reports finalized to the
// agent's frontier. An id the agent's node did not send is ignored.
func (n *Navigator) ConfirmOwn(agent string, id ethcommon.Hash) error {
	n.frontierMu.Lock()
	pending := n.frontiers.Document(agent).GetSubCollection(pendingCollection)
	fields, err := pending.Document(id.Hex()).Fields()
	n.frontierMu.Unlock()
	if err != nil || len(fields) == 0 {
		return err
	}
	pointers, err := hashesOf(fields["pointers"])
	if err != nil {
		return err
	}
	if err := n.finalized(agent, id, pointers); err != nil {
		return err
	}
	n.frontierMu.Lock()
	defer n.frontierMu.Unlock()
	return pending.Delete(id.Hex())
}
