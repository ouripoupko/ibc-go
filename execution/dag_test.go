package execution

import (
	"crypto/ecdsa"
	"errors"
	"os"
	"slices"
	"strings"
	"testing"

	ethcommon "github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/core/rawdb"

	"github.com/ouripoupko/ibc-go/common"
	"github.com/ouripoupko/ibc-go/identity"
)

// pointedRecord is the record of a transaction of key's with the pointers given.
func pointedRecord(t *testing.T, key *ecdsa.PrivateKey, kind, body string, agentPointers, contractPointers []ethcommon.Hash) Record {
	t.Helper()
	tx := identity.Transaction{Contract: contract, Kind: kind, Agent: identity.Address(key), Nonce: identity.NewNonce(),
		Body: body, AgentPointers: agentPointers, ContractPointers: contractPointers}
	if kind != identity.KindJoin {
		tx.SourceHash = identity.SourceHash(testSource)
	}
	stx, err := identity.SignTx(tx, identity.Secp256k1Signer{Key: key})
	if err != nil {
		t.Fatal(err)
	}
	id, err := stx.Verify()
	if err != nil {
		t.Fatal(err)
	}
	rec := Record{Action: ActionForKind[kind], Contract: contract, Agent: stx.Tx.Agent.Hex(), HashCode: id.Hex(),
		Timestamp: "20240102030500000000", Tx: &stx}
	if kind == identity.KindCall {
		body, _ := stx.Tx.ParseBody()
		call := body.(*identity.CallBody)
		rec.SetCall(call.To, call.Data)
	}
	return rec
}

// Each copy of a contract keeps its frontier: the records no valid record
// points to. Partners refuse a transaction whose contract pointers are not
// records of the contract, whose agent pointers are another agent's records
// of the contract, or whose source hash is another contract's.
func TestContractFrontier(t *testing.T) {
	owner, carol := newKey(t), newKey(t)
	bin, _ := os.ReadFile("../examples/build/Chat.bin")
	chat := abisOf(t, "../examples/build/Chat.abi", "Chat.sol:Chat")
	doc := common.NewMemoryDocument(map[string]any{
		common.KeyPID: identity.Address(owner).Hex(), common.KeyAddress: "http://owner.example",
		common.KeyCode: strings.TrimSpace(string(bin)), KeySource: testSource,
		common.KeyArgs: constructorArgs(t, "../examples/build/Chat.abi", `{"initialTopic": "lunch"}`),
	})
	a := &agent{me: alice, doc: doc, db: rawdb.NewMemoryDatabase(), ledger: &MemoryLedger{}}
	a.exec = NewContractExecution(a.doc, contract, alice, a.db, a.ledger)
	if ok, err := a.exec.Create(Record{Action: ActionDeployContract, Timestamp: createdAt}); err != nil || !ok {
		t.Fatalf("Create = %v, %v", ok, err)
	}
	post := callBody(t, chat, "post", `{"text":"hi"}`)
	id := func(r Record) ethcommon.Hash { return ethcommon.HexToHash(r.HashCode) }
	frontier := func(want ...Record) {
		t.Helper()
		got, err := frontierOf(a.doc)
		if err != nil {
			t.Fatal(err)
		}
		ids := make([]ethcommon.Hash, len(want))
		for i, r := range want {
			ids[i] = id(r)
		}
		if !slices.Equal(got, ids) {
			t.Fatalf("frontier = %v, want %v", got, ids)
		}
	}
	refused := func(name string, r Record) {
		t.Helper()
		if out := a.apply(t, r); !errors.Is(out.Err, ErrBadPointers) {
			t.Fatalf("%s: %+v", name, out)
		}
	}

	join := pointedRecord(t, carol, identity.KindJoin, joinBody(newKey(t)), nil, nil)
	if out := a.apply(t, join); out.Decision == nil || !*out.Decision {
		t.Fatalf("join = %+v", out)
	}
	frontier(join)
	r2 := pointedRecord(t, owner, identity.KindCall, post, nil, []ethcommon.Hash{id(join)})
	if out := a.apply(t, r2); out.Err != nil {
		t.Fatalf("a call pointing to the join: %v", out.Err)
	}
	frontier(r2)
	// Carol had not seen r2: she points to the join again, and to her own join.
	r3 := pointedRecord(t, carol, identity.KindCall, post, []ethcommon.Hash{id(join)}, []ethcommon.Hash{id(join)})
	if out := a.apply(t, r3); out.Err != nil {
		t.Fatalf("a call pointing to an older record: %v", out.Err)
	}
	frontier(r2, r3)
	// An agent pointer to a record of another contract cannot be checked: it is taken.
	elsewhere := ethcommon.HexToHash("0xe15e")
	r4 := pointedRecord(t, owner, identity.KindCall, post, []ethcommon.Hash{elsewhere}, []ethcommon.Hash{id(r2), id(r3)})
	if out := a.apply(t, r4); out.Err != nil {
		t.Fatalf("a call pointing elsewhere: %v", out.Err)
	}
	frontier(r4)

	bad := []Record{
		pointedRecord(t, owner, identity.KindCall, post, nil, []ethcommon.Hash{elsewhere}),
		pointedRecord(t, owner, identity.KindCall, post, []ethcommon.Hash{id(r3)}, nil), // carol's
	}
	refused("a contract pointer to no record of the contract", bad[0])
	refused("an agent pointer to another agent's record", bad[1])
	other := pointedRecord(t, owner, identity.KindCall, post, nil, nil)
	stx := *other.Tx
	stx.Tx.SourceHash = identity.SourceHash(identity.Sources{"Other.sol": "another source"})
	signed, _ := identity.SignTx(stx.Tx, identity.Secp256k1Signer{Key: owner})
	sid, _ := signed.Verify()
	other.Tx, other.HashCode = &signed, sid.Hex()
	refused("another contract's source hash", other)
	// A refused record is in the frontier, but takes nothing out of it.
	frontier(r4, bad[0], bad[1], other)
	// A refused membership change is refused.
	leave := pointedRecord(t, carol, identity.KindLeave, `{}`, nil, []ethcommon.Hash{elsewhere})
	if out := a.apply(t, leave); out.Decision == nil || *out.Decision {
		t.Fatalf("a leave with a bad pointer: %+v", out)
	}
	if ok, _ := a.doc.GetSubCollection(PartnersCollection).Has(identity.Address(carol).Hex()); !ok {
		t.Fatal("carol left")
	}

	// Applying the last record again (a crash before the cursor moved on)
	// changes nothing more.
	before := a.doc.Snapshot()[KeyFrontier]
	if err := a.exec.track(9, leave, false); err != nil {
		t.Fatal(err)
	}
	if after := a.doc.Snapshot()[KeyFrontier]; !slices.Equal(after.([]string), before.([]string)) {
		t.Fatalf("frontier after a repeat = %v, want %v", after, before)
	}
}

// The agent's frontier on its node: its finalized transactions, in every
// contract, that none of its finalized transactions points to.
func TestAgentFrontier(t *testing.T) {
	n := NewNavigator(Config{DB: rawdb.NewMemoryDatabase()})
	defer n.Close()
	key := newKey(t)
	agent := identity.Address(key).Hex()
	h := func(s string) ethcommon.Hash { return ethcommon.HexToHash(s) }
	check := func(want ...ethcommon.Hash) {
		t.Helper()
		got, err := n.AgentFrontier(agent)
		if err != nil {
			t.Fatal(err)
		}
		if !slices.Equal(got, want) {
			t.Fatalf("agent frontier = %v, want %v", got, want)
		}
	}
	mustOK := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	// r1, then r2 and r3 at the same time (both point to r1), then r4 after both.
	mustOK(n.finalized(agent, h("0x1"), nil))
	mustOK(n.finalized(agent, h("0x2"), []ethcommon.Hash{h("0x1")}))
	mustOK(n.finalized(agent, h("0x3"), []ethcommon.Hash{h("0x1")}))
	check(h("0x2"), h("0x3"))
	mustOK(n.finalized(agent, h("0x4"), []ethcommon.Hash{h("0x2"), h("0x3")}))
	check(h("0x4"))
	// A record heard again, or after the one that points to it, stays out.
	mustOK(n.finalized(agent, h("0x2"), []ethcommon.Hash{h("0x1")}))
	mustOK(n.finalized(agent, h("0x6"), []ethcommon.Hash{h("0x4"), h("0x5")}))
	mustOK(n.finalized(agent, h("0x5"), nil))
	check(h("0x6"))

	// Another agent's records are not the agent's.
	other := pointedRecord(t, newKey(t), identity.KindCall, `{"data":"0x12345678"}`, nil, nil)
	mustOK(n.ownRecord(agent, other))
	check(h("0x6"))
	mine := pointedRecord(t, key, identity.KindCall, `{"data":"0x12345678"}`, []ethcommon.Hash{h("0x6")}, nil)
	mustOK(n.ownRecord(agent, mine))
	check(ethcommon.HexToHash(mine.HashCode))

	// A guest's transaction counts once a host reports it.
	sent := pointedRecord(t, key, identity.KindCall, `{"data":"0x12345678"}`, []ethcommon.Hash{ethcommon.HexToHash(mine.HashCode)}, nil)
	mustOK(n.ExpectOwn(agent, *sent.Tx))
	mustOK(n.ConfirmOwn(agent, h("0x99"))) // not sent from here: ignored
	check(ethcommon.HexToHash(mine.HashCode))
	mustOK(n.ConfirmOwn(agent, ethcommon.HexToHash(sent.HashCode)))
	check(ethcommon.HexToHash(sent.HashCode))
}
