package dispatcher

import (
	"errors"

	ethcommon "github.com/ethereum/go-ethereum/common"

	"github.com/ouripoupko/ibc-go/execution"
	"github.com/ouripoupko/ibc-go/identity"
)

// actionGetFrontier gives a signer what goes in the agent's next transaction
// in a contract, beyond what it asks for: the pointers of the DAG of
// transactions, and the contract's source hash (docs/keys.md).
const actionGetFrontier = "get_frontier"

// frontier is what a signer puts in a transaction: the agent's frontier, the
// contract's (empty when the agent has no copy of it: a deploy, a join, a
// guest), and the contract's source hash (none when the node does not know
// the contract).
type frontier struct {
	AgentPointers    []ethcommon.Hash `json:"agentPointers"`
	ContractPointers []ethcommon.Hash `json:"contractPointers"`
	SourceHash       *ethcommon.Hash  `json:"sourceHash,omitempty"`
}

// frontierOf returns the frontier for agent's next transaction in contract
// (none: a deploy).
func (d *Dispatcher) frontierOf(agent, contract string) (frontier, error) {
	f := frontier{AgentPointers: []ethcommon.Hash{}, ContractPointers: []ethcommon.Hash{}}
	pointers, err := d.navigator.AgentFrontier(agent)
	if err != nil {
		return f, err
	}
	f.AgentPointers = append(f.AgentPointers, pointers...)
	if contract == "" {
		return f, nil
	}
	if pointers, err = d.navigator.ContractFrontier(agent, contract); err != nil {
		return f, err
	}
	f.ContractPointers = append(f.ContractPointers, pointers...)
	hash, err := d.sourceHash(agent, contract)
	if errors.Is(err, execution.ErrUnknownContract) {
		return f, nil
	}
	if err != nil {
		return f, err
	}
	f.SourceHash = &hash
	return f, nil
}

// getFrontier serves get_frontier, to the agent only: apps never sign
// transactions.
func (d *Dispatcher) getFrontier(auth string, record execution.Record) (any, error) {
	c, err := d.authorizeURL(auth, record, actionGetFrontier)
	if err != nil {
		return nil, err
	}
	if !c.owner() {
		return nil, errors.New("only the agent signs transactions: an app may not ask this")
	}
	return d.frontierOf(record.Agent, record.Contract)
}

// pointed sets a transaction the node signs under a grant in the DAG: its
// pointers, and the contract's source hash where the body does not say it.
func (d *Dispatcher) pointed(tx identity.Transaction) (identity.Transaction, error) {
	f, err := d.frontierOf(tx.Agent.Hex(), tx.Contract)
	if err != nil {
		return tx, err
	}
	tx.AgentPointers, tx.ContractPointers = f.AgentPointers, f.ContractPointers
	if f.SourceHash != nil && tx.Kind != identity.KindJoin {
		tx.SourceHash = *f.SourceHash
	}
	return tx, nil
}
