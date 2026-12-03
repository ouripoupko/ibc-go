package node

import (
	"encoding/json"
	"slices"
	"testing"

	ethcommon "github.com/ethereum/go-ethereum/common"

	"github.com/ouripoupko/ibc-go/identity"
)

// Every transaction points to the agent's latest finalized transactions, in
// any contract, and to its contract's: the node keeps both frontiers and
// gives them to signers (get_frontier).
func TestFrontiers(t *testing.T) {
	a := startNode(t, Config{})
	alice := newUser(t)
	events := openStream(t, a.URL, alice, "")
	alice.register(t, a, events)
	type frontier struct {
		AgentPointers    []ethcommon.Hash `json:"agentPointers"`
		ContractPointers []ethcommon.Hash `json:"contractPointers"`
		SourceHash       *ethcommon.Hash  `json:"sourceHash"`
	}
	get := func(contract string) frontier {
		t.Helper()
		raw, _ := json.Marshal(alice.get(t, a, "get_frontier", contract))
		var f frontier
		if err := json.Unmarshal(raw, &f); err != nil {
			t.Fatalf("get_frontier = %s", raw)
		}
		return f
	}
	ids := func(s ...string) []ethcommon.Hash {
		out := make([]ethcommon.Hash, len(s))
		for i, x := range s {
			out[i] = ethcommon.HexToHash(x)
		}
		return out
	}
	expect := func(name string, got, want []ethcommon.Hash) {
		t.Helper()
		if !slices.Equal(got, want) {
			t.Fatalf("%s = %v, want %v", name, got, want)
		}
	}

	if f := get(""); len(f.AgentPointers) != 0 || f.SourceHash != nil {
		t.Fatalf("a new agent's frontier = %+v", f)
	}
	c1 := alice.deploy(t, a, events, "Registry", "", map[string]any{"initialName": "one", "start": 0})
	expect("after a deploy", get("").AgentPointers, ids(c1))
	c2 := alice.deploy(t, a, events, "Registry", "", map[string]any{"initialName": "two", "start": 0})
	expect("after a second deploy", get("").AgentPointers, ids(c2))
	w1 := alice.write(t, a, events, c1, "setValue", map[string]any{"value": 1})["request"].(string)
	f := get(c2)
	expect("the agent's frontier, from another contract", f.AgentPointers, ids(w1))
	expect("the other contract's frontier", f.ContractPointers, ids(c2))
	if want := identity.SourceHash(readSource(t, "Registry")); f.SourceHash == nil || *f.SourceHash != want {
		t.Fatalf("source hash = %v, want %s", f.SourceHash, want.Hex())
	}
	expect("the contract's frontier", get(c1).ContractPointers, ids(w1))

	// Only the agent asks: an app never signs transactions.
	if got := getAuth(t, a.URL, alice.id, "get_frontier", c1, ""); !isMessage(got) {
		t.Fatalf("get_frontier without a signed query = %v", got)
	}
}

func isMessage(v any) bool {
	m, ok := v.(map[string]any)
	_, has := m["message"]
	return ok && has
}
