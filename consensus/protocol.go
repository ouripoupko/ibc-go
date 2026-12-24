package consensus

import (
	"fmt"

	ethcommon "github.com/ethereum/go-ethereum/common"

	"github.com/ouripoupko/ibc-go/execution"
)

// Protocol versions on the wire (docs/architecture.md, "Versions"). Every
// message to another node says which protocol version it is of: the
// contract's ("protocol"), if the sending node has a copy of the contract;
// otherwise, the versions the sending node runs ("minProtocol" and
// "maxProtocol"), as a joining node does. A message that says neither comes
// from a node from before versions, which runs version 1. A node refuses a
// message of a contract it keeps at another version, and a welcome into a
// contract of a version it does not run.

// noteVersion remembers a contract's protocol version, for the messages this
// node sends about it. A contract's version never changes yet; once a record
// can move it to another (docs/open-issues.md), this must follow it.
func (r *Router) noteVersion(contract string, v uint64) {
	r.mu.Lock()
	r.versions[contract] = v
	r.mu.Unlock()
}

// contractVersion returns the protocol version of a contract this node keeps
// a copy of, as a partner (from any of its agents' copies) or as a guest's
// node it heard of; false if it does not know.
func (r *Router) contractVersion(contract string) (uint64, bool) {
	r.mu.Lock()
	v, ok := r.versions[contract]
	var agents []ethcommon.Address
	if !ok {
		for k := range r.miners {
			if k.contract == contract {
				agents = append(agents, k.agent)
			}
		}
	}
	r.mu.Unlock()
	if ok {
		return v, true
	}
	for _, a := range agents {
		if v, ok, err := r.cfg.Execution.ProtocolVersion(a.Hex(), contract); err == nil && ok {
			r.noteVersion(contract, v)
			return v, true
		}
	}
	return 0, false
}

// stampVersion adds to a message the protocol version it is of.
func stampVersion(msg map[string]any, version uint64, known bool) map[string]any {
	out := make(map[string]any, len(msg)+2)
	for k, v := range msg {
		out[k] = v
	}
	if known {
		out["protocol"] = version
	} else {
		out["minProtocol"] = execution.MinProtocolVersion
		out["maxProtocol"] = execution.ProtocolVersion
	}
	return out
}

// versionsOf returns the protocol versions a message is of.
func versionsOf(msg wireMessage) (lo, hi uint64) {
	switch {
	case msg.Protocol != 0:
		return msg.Protocol, msg.Protocol
	case msg.MinProtocol != 0 || msg.MaxProtocol != 0:
		return msg.MinProtocol, msg.MaxProtocol
	}
	return 1, 1 // a node from before versions
}

// checkVersion checks a message's protocol version against agent's copy of
// the contract here, or, without one, against the versions this node runs.
func (r *Router) checkVersion(agent ethcommon.Address, contract string, msg wireMessage) error {
	local, ok, err := r.cfg.Execution.ProtocolVersion(agent.Hex(), contract)
	if err != nil {
		return err
	}
	lo, hi := versionsOf(msg)
	if !ok {
		if lo == hi && !execution.SupportsProtocol(lo) {
			return execution.UnsupportedProtocol(lo)
		}
		return nil
	}
	if local < lo || local > hi {
		what := fmt.Sprintf("version %d", lo)
		if lo != hi {
			what = fmt.Sprintf("versions %d to %d", lo, hi)
		}
		return fmt.Errorf("%w: contract %s runs protocol version %d, the sending node runs %s",
			execution.ErrUnsupportedProtocol, contract, local, what)
	}
	return nil
}

// refuseWelcome gives up the agent's pending join of a contract whose
// version this node does not run, and tells the agent why.
func (r *Router) refuseWelcome(agent ethcommon.Address, contract string, err error) {
	p, perr := r.pending(agent, contract)
	if perr != nil || p == nil {
		return
	}
	r.retreat(agent, contract, p, p.TxID, "", err.Error())
}
