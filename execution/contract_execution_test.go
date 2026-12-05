package execution

import (
	"crypto/ecdsa"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"reflect"
	"strings"
	"testing"

	ethcommon "github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/common/hexutil"
	"github.com/ethereum/go-ethereum/core/rawdb"
	"github.com/ethereum/go-ethereum/core/vm"
	"github.com/ethereum/go-ethereum/crypto"
	"github.com/ethereum/go-ethereum/ethdb"

	"github.com/ouripoupko/ibc-go/common"
	"github.com/ouripoupko/ibc-go/identity"
)

const (
	alice     = "alice-pid"
	bob       = "bob-pid"
	contract  = "contract-hash-1"
	createdAt = "20240102030405123456"
)

// agent is one partner running the contract: its own document, store,
// ledger.
type agent struct {
	me     string
	doc    *common.MemoryDocument
	db     ethdb.Database
	ledger *MemoryLedger
	exec   *ContractExecution
}

// testSource stands for the test contracts' Solidity source: joins and
// grants name its hash.
var testSource = identity.Sources{"Test.sol": "// the test contract's source"}

var testSourceHash = identity.SourceHash(testSource).Hex()

// abisOf reads the ABI of a compiled test contract (path is its .abi file),
// as the ABIs of a source of that one contract.
func abisOf(t *testing.T, path, name string) *common.ABISet {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	set, err := common.NewABISet(map[string]json.RawMessage{name: raw})
	if err != nil {
		t.Fatal(err)
	}
	return set
}

func registryABIs(t *testing.T) *common.ABISet {
	return abisOf(t, "../testdata/Registry.abi", "Registry.sol:Registry")
}

// encode is the calldata of a call of method with values (JSON).
func encode(t *testing.T, set *common.ABISet, method, values string) []byte {
	t.Helper()
	var v map[string]any
	if err := DecodeJSON([]byte(values), &v); err != nil {
		t.Fatal(err)
	}
	if v == nil {
		v = map[string]any{}
	}
	f, err := set.Function(method)
	if err != nil {
		return []byte{0xde, 0xad, 0xbe, 0xef} // a function the contract does not have
	}
	data, err := f.Encode(v)
	if err != nil {
		t.Fatal(err)
	}
	return data
}

// callBody is a call transaction's body.
func callBody(t *testing.T, set *common.ABISet, method, values string) string {
	t.Helper()
	return fmt.Sprintf(`{"data":%q}`, hexutil.Encode(encode(t, set, method, values)))
}

// decoded decodes what method returned (hex).
func decoded(t *testing.T, set *common.ABISet, method string, value any) any {
	t.Helper()
	f, err := set.Function(method)
	if err != nil {
		t.Fatal(err)
	}
	ret, ok := value.(string)
	if !ok {
		t.Fatalf("%s returned %v (%T), want hex", method, value, value)
	}
	v, err := f.Decode(hexutil.MustDecode(ret))
	if err != nil {
		t.Fatal(err)
	}
	return v
}

// constructorArgs encodes constructor arguments (JSON) with an ABI file.
func constructorArgs(t *testing.T, path, values string) string {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var items []json.RawMessage
	if err := json.Unmarshal(raw, &items); err != nil {
		t.Fatal(err)
	}
	var v map[string]any
	if err := DecodeJSON([]byte(values), &v); err != nil {
		t.Fatal(err)
	}
	for _, item := range items {
		if strings.Contains(string(item), `"type":"constructor"`) {
			args, err := common.EncodeItem(item, v)
			if err != nil {
				t.Fatal(err)
			}
			return hexutil.Encode(args)
		}
	}
	return "0x"
}

// deployMessage is the deploy record's message, which the navigator stores
// as the contract document.
func deployMessage(t *testing.T) map[string]any {
	t.Helper()
	bin, err := os.ReadFile("../testdata/Registry.bin")
	if err != nil {
		t.Fatal(err)
	}
	return map[string]any{
		common.KeyPID:     alice,
		common.KeyAddress: "http://alice.example",
		common.KeyProfile: map[string]any{"name": "Alice"},
		common.KeyCode:    "0x" + strings.TrimSpace(string(bin)),
		common.KeyArgs:    constructorArgs(t, "../testdata/Registry.abi", `{"initialName": "registry", "start": 7}`),
		KeySource:         testSource,
	}
}

// newAgent creates the contract on a fresh agent, as deploy_contract does.
func newAgent(t *testing.T, me string) *agent {
	t.Helper()
	a := &agent{
		me:     me,
		doc:    common.NewMemoryDocument(deployMessage(t)),
		db:     rawdb.NewMemoryDatabase(),
		ledger: &MemoryLedger{},
	}
	a.exec = NewContractExecution(a.doc, contract, me, a.db, a.ledger)
	ok, err := a.exec.Create(Record{
		Type: "PUT", Action: "deploy_contract", Agent: alice,
		Timestamp: createdAt, HashCode: contract,
	})
	if err != nil || !ok {
		t.Fatalf("Create = %v, %v", ok, err)
	}
	return a
}

func record(t *testing.T, raw string) Record {
	t.Helper()
	r, err := DecodeRecord([]byte(raw))
	if err != nil {
		t.Fatal(err)
	}
	return r
}

// writeRecord is a call of the Registry's method, as a record.
func writeRecord(t *testing.T, agentID, method, values, timestamp string) Record {
	return record(t, fmt.Sprintf(`{"type":"POST","action":"contract_write","contract":%q,
		"agent":%q,"data":%q,"message":{},"timestamp":%q,"hash_code":"h"}`,
		contract, agentID, hexutil.Encode(encode(t, registryABIs(t), method, values)), timestamp))
}

func viewRecord(t *testing.T, agentID, method, values string) Record {
	return record(t, fmt.Sprintf(`{"agent":%q,"data":%q,"message":{}}`,
		agentID, hexutil.Encode(encode(t, registryABIs(t), method, values))))
}

// view reads the Registry's method, and decodes what it returns.
func (a *agent) view(t *testing.T, method, values string) any {
	t.Helper()
	res, err := a.exec.Call(viewRecord(t, a.me, method, values), false)
	if err != nil {
		t.Fatalf("view %s: %v", method, err)
	}
	return decoded(t, registryABIs(t), method, res.Value)
}

func (a *agent) storedRoot(t *testing.T) ethcommon.Hash {
	t.Helper()
	v, _ := a.doc.Get(common.KeyStateRoot)
	s, ok := v.(string)
	if !ok {
		t.Fatalf("state_root = %v", v)
	}
	return ethcommon.HexToHash(s)
}

// 1. Deployment with a constructor argument.
func TestDeployWithConstructorArguments(t *testing.T) {
	a := newAgent(t, alice)

	if got := a.view(t, "name", `{}`); got != "registry" {
		t.Errorf("name = %v, want registry", got)
	}
	if got := a.view(t, "counter", `{}`); got != "7" {
		t.Errorf("counter = %v, want 7", got)
	}
	addr, _ := a.doc.Get(common.KeyEVMAddress)
	if addr != a.exec.State().Address().Hex() || a.exec.State().Address() == (ethcommon.Address{}) {
		t.Errorf("evm_address = %v", addr)
	}
	if a.storedRoot(t) != a.exec.State().Root() {
		t.Errorf("stored root %s != state root %s", a.storedRoot(t), a.exec.State().Root())
	}
	if id, _ := a.doc.Get("id"); id != contract {
		t.Errorf("id = %v", id)
	}
	// The creator becomes the first partner, as in Python.
	partner, _ := a.doc.GetSubCollection(PartnersCollection).Document(alice).Fields()
	ok, _ := a.doc.GetSubCollection(PartnersCollection).Has(alice)
	if !ok || partner["address"] != "http://alice.example" {
		t.Errorf("creator partner = %v, %v", partner, ok)
	}
	if n := len(a.ledger.All()); n != 1 {
		t.Errorf("ledger has %d records, want 1", n)
	}
}

// 2. A write call changes the state and the root; msg.sender is the agent's address.
func TestWriteCallChangesStateAndRoot(t *testing.T) {
	a := newAgent(t, alice)
	before := a.exec.State().Root()
	ts := "20240102030500000000"

	res, err := a.exec.Call(writeRecord(t, bob, "setValue", `{"value": 42}`, ts), true)
	if err != nil {
		t.Fatal(err)
	}
	if v := decoded(t, registryABIs(t), "setValue", res.Value); v != "8" {
		t.Errorf("setValue returned %v, want 8", v)
	}
	if res.StateRoot == before {
		t.Error("root did not change")
	}
	if res.StateRoot != a.storedRoot(t) || res.StateRoot != a.exec.State().Root() {
		t.Errorf("returned root %s, stored %s", res.StateRoot, a.storedRoot(t))
	}
	if bn, _ := a.doc.Get(common.KeyBlockNumber); bn != uint64(2) {
		t.Errorf("block_number = %v, want 2", bn)
	}

	bobAddr := common.AgentAddress(bob)
	if got := a.view(t, "getValue", fmt.Sprintf(`{"who": %q}`, bobAddr.Hex())); got != "42" {
		t.Errorf("getValue(bob) = %v, want 42", got)
	}
	info, ok := a.view(t, "info", `{}`).([]any)
	if !ok || len(info) != 4 {
		t.Fatalf("info = %v", info)
	}
	if info[3] != bobAddr.Hex() {
		t.Errorf("msg.sender = %v, want AgentAddress(bob) = %s", info[3], bobAddr.Hex())
	}
	wantTime, _ := common.ParseTimestamp(ts)
	if info[2] != fmt.Sprint(wantTime) {
		t.Errorf("block.timestamp = %v, want %d", info[2], wantTime)
	}
	if n := len(a.ledger.All()); n != 2 {
		t.Errorf("ledger has %d records, want 2", n)
	}
}

// 3. A view call changes neither the state nor the root.
func TestViewCallChangesNothing(t *testing.T) {
	a := newAgent(t, alice)
	if _, err := a.exec.Call(writeRecord(t, bob, "setValue", `{"value": 1}`, "20240102030500000000"), true); err != nil {
		t.Fatal(err)
	}
	root := a.exec.State().Root()
	doc := a.doc.Snapshot()
	records := len(a.ledger.All())

	if got := a.view(t, "counter", `{}`); got != "8" {
		t.Errorf("counter = %v, want 8", got)
	}
	// Even a state-changing function, run as a read, changes nothing.
	if _, err := a.exec.Call(viewRecord(t, bob, "setValue", `{"value": 99}`), false); err != nil {
		t.Errorf("read-only setValue: %v", err)
	}

	if a.exec.State().Root() != root {
		t.Error("root changed")
	}
	if !reflect.DeepEqual(a.doc.Snapshot(), doc) {
		t.Errorf("document changed: %v -> %v", doc, a.doc.Snapshot())
	}
	if got := a.view(t, "counter", `{}`); got != "8" {
		t.Errorf("counter after views = %v, want 8", got)
	}
	if got := a.view(t, "getValue", fmt.Sprintf(`{"who": %q}`, common.AgentAddress(bob).Hex())); got != "1" {
		t.Errorf("getValue(bob) = %v, want 1", got)
	}
	if n := len(a.ledger.All()); n != records {
		t.Errorf("view calls were logged")
	}
}

// 4. A revert leaves the state and the root as they were, and returns the reason.
func TestRevertRollsBackEverything(t *testing.T) {
	a := newAgent(t, alice)
	if _, err := a.exec.Call(writeRecord(t, bob, "setValue", `{"value": 5}`, "20240102030500000000"), true); err != nil {
		t.Fatal(err)
	}
	root := a.exec.State().Root()
	info := a.view(t, "info", `{}`)

	res, err := a.exec.Call(writeRecord(t, bob, "setThenFail", `{"value": 6}`, "20240102030600000000"), true)
	var ce *common.ContractError
	if !errors.As(err, &ce) || !errors.Is(err, vm.ErrExecutionReverted) {
		t.Fatalf("err = %v, want reverted ContractError", err)
	}
	if ce.Reason != "setThenFail: rejected" || !strings.Contains(err.Error(), "setThenFail: rejected") {
		t.Errorf("reason = %q, error = %q", ce.Reason, err)
	}
	if res.StateRoot != root || a.exec.State().Root() != root || a.storedRoot(t) != root {
		t.Error("root changed after revert")
	}
	if got := a.view(t, "info", `{}`); fmt.Sprint(got) != fmt.Sprint(info) {
		t.Errorf("state changed after revert: %v -> %v", info, got)
	}
	if got := a.view(t, "getValue", fmt.Sprintf(`{"who": %q}`, common.AgentAddress(bob).Hex())); got != "5" {
		t.Errorf("getValue(bob) = %v, want 5", got)
	}
	// The record was logged, so the block number still advances.
	if bn, _ := a.doc.Get(common.KeyBlockNumber); bn != uint64(3) {
		t.Errorf("block_number = %v, want 3", bn)
	}
}

// 5. Two partners running the same records reach identical roots at every step.
func TestDeterminismAcrossPartners(t *testing.T) {
	a := newAgent(t, alice)
	b := newAgent(t, bob)
	if a.exec.State().Root() != b.exec.State().Root() {
		t.Fatalf("roots differ after deploy: %s vs %s", a.exec.State().Root(), b.exec.State().Root())
	}
	if a.exec.State().Address() != b.exec.State().Address() {
		t.Fatal("contract addresses differ")
	}

	type step struct {
		rec       Record
		shouldLog bool
	}
	steps := []step{
		{writeRecord(t, alice, "setValue", `{"value": 10}`, "20240102030500000000"), true},
		{writeRecord(t, bob, "setValue", `{"value": 20}`, "20240102030510000000"), true},
		{writeRecord(t, bob, "setThenFail", `{"value": 30}`, "20240102030520000000"), true},
		{viewRecord(t, alice, "info", `{}`), false},
		{writeRecord(t, alice, "setValue", `{"value": "1000000000000000000000"}`, "20240102030530000000"), true},
		{writeRecord(t, bob, "nope", `{}`, "20240102030540000000"), true},
		{writeRecord(t, alice, "setValue", `{"value": 11}`, "20240102030550123456"), true},
	}
	roots := map[ethcommon.Hash]bool{a.exec.State().Root(): true}
	for i, s := range steps {
		ra, errA := a.exec.Call(s.rec, s.shouldLog)
		rb, errB := b.exec.Call(s.rec, s.shouldLog)
		if fmt.Sprint(errA) != fmt.Sprint(errB) {
			t.Fatalf("step %d: errors differ: %v vs %v", i, errA, errB)
		}
		if ra.StateRoot != rb.StateRoot || a.exec.State().Root() != b.exec.State().Root() {
			t.Fatalf("step %d: roots differ: %s vs %s", i, ra.StateRoot, rb.StateRoot)
		}
		if ra.BlockNumber != rb.BlockNumber || fmt.Sprint(ra.Value) != fmt.Sprint(rb.Value) {
			t.Fatalf("step %d: results differ: %+v vs %+v", i, ra, rb)
		}
		roots[ra.StateRoot] = true
	}
	// deploy + 4 successful writes give 5 distinct roots.
	if len(roots) != 5 {
		t.Errorf("saw %d distinct roots, want 5", len(roots))
	}
	if !reflect.DeepEqual(a.doc.Snapshot(), b.doc.Snapshot()) {
		t.Errorf("documents differ:\n%v\n%v", a.doc.Snapshot(), b.doc.Snapshot())
	}
}

// signedRecord builds the record of a transaction signed by the agent's root
// key, as consensus hands it to execution.
func signedRecord(t *testing.T, key *ecdsa.PrivateKey, kind, contractID, body, timestamp string) Record {
	t.Helper()
	tx := identity.Transaction{Contract: contractID, Kind: kind, Agent: identity.Address(key), Nonce: identity.NewNonce(), Body: body}
	if kind != identity.KindJoin && kind != identity.KindDeploy {
		tx.SourceHash = identity.SourceHash(testSource) // a join's and a deploy's come from the body
	}
	stx, err := identity.SignTx(tx, identity.Secp256k1Signer{Key: key})
	if err != nil {
		t.Fatal(err)
	}
	id, err := stx.Verify()
	if err != nil {
		t.Fatal(err)
	}
	rec := Record{Action: ActionForKind[kind], Contract: contractID, Agent: stx.Tx.Agent.Hex(),
		HashCode: id.Hex(), Timestamp: timestamp, Tx: &stx}
	if kind == identity.KindCall {
		parsed, err := stx.Tx.ParseBody()
		if err != nil {
			t.Fatal(err)
		}
		call := parsed.(*identity.CallBody)
		rec.SetCall(call.To, call.Data)
	}
	return rec
}

// apply logs a record and applies it, as the navigator does.
func (a *agent) apply(t *testing.T, rec Record) Outcome {
	t.Helper()
	if err := a.ledger.Log(rec); err != nil {
		t.Fatal(err)
	}
	var out Outcome
	if err := a.exec.Replay(func(o Outcome) { out = o }); err != nil {
		t.Fatal(err)
	}
	return out
}

func newKey(t *testing.T) *ecdsa.PrivateKey {
	k, err := crypto.GenerateKey()
	if err != nil {
		t.Fatal(err)
	}
	return k
}

func joinBody(key *ecdsa.PrivateKey) string {
	return fmt.Sprintf(`{"node":"http://node.example","nodeKey":%q,"profile":"p","sourceHash":%q}`, identity.Address(key).Hex(), testSourceHash)
}

// A contract without approve_partner: joins are approved, leaving oneself is
// approved, and no one removes another.
func TestMembershipDecisionsByDefault(t *testing.T) {
	a := newAgent(t, alice)
	carol := newKey(t)
	partners := a.doc.GetSubCollection(PartnersCollection)
	ts := "20240102030500000000"

	join := signedRecord(t, carol, identity.KindJoin, contract, joinBody(newKey(t)), ts)
	if out := a.apply(t, join); out.Decision == nil || !*out.Decision || out.Value != true {
		t.Fatalf("join outcome = %+v", out)
	}
	if ok, _ := partners.Has(identity.Address(carol).Hex()); !ok {
		t.Fatal("carol was not added as a partner")
	}
	if approved, known, _ := Decision(a.doc, join.HashCode); !known || !approved {
		t.Fatalf("stored decision = %v, %v", approved, known)
	}

	// A removal of another member is not a valid transaction.
	removal, _ := identity.SignTx(identity.Transaction{Kind: identity.KindLeave, Contract: contract, Agent: identity.Address(carol),
		Nonce: "r", Body: fmt.Sprintf(`{"member":%q}`, common.AgentAddress(alice).Hex())}, identity.Secp256k1Signer{Key: carol})
	if _, err := removal.Verify(); err == nil {
		t.Fatal("a removal of another member was accepted")
	}

	newNode := newKey(t)
	rotate := signedRecord(t, carol, identity.KindRotateKey, contract,
		fmt.Sprintf(`{"node":"http://new.example","nodeKey":%q}`, identity.Address(newNode).Hex()), ts)
	if out := a.apply(t, rotate); out.Decision == nil || !*out.Decision {
		t.Fatalf("rotate outcome = %+v", out)
	}
	p, _ := partners.Document(identity.Address(carol).Hex()).Fields()
	if p["nodeKey"] != identity.Address(newNode).Hex() || p["address"] != "http://new.example" {
		t.Fatalf("partner after rotation = %v", p)
	}

	leave := signedRecord(t, carol, identity.KindLeave, contract, `{}`, ts)
	if out := a.apply(t, leave); out.Decision == nil || !*out.Decision {
		t.Fatalf("leave outcome = %+v", out)
	}
	if ok, _ := partners.Has(identity.Address(carol).Hex()); ok {
		t.Fatal("carol is still a partner after leaving")
	}
	// Decisions do not touch the EVM state, but each advances the cursor.
	if bn, _ := a.doc.Get(common.KeyBlockNumber); bn != uint64(4) {
		t.Fatalf("block_number = %v, want 4", bn)
	}
}

// An address update changes only the URL of a known agent's node; a
// stranger's is refused and leaves no partner behind.
func TestUpdateAddress(t *testing.T) {
	a := newAgent(t, alice)
	carol, stranger := newKey(t), newKey(t)
	partners := a.doc.GetSubCollection(PartnersCollection)
	ts := "20240102030500000000"
	nodeKey := newKey(t)
	if out := a.apply(t, signedRecord(t, carol, identity.KindJoin, contract, joinBody(nodeKey), ts)); out.Decision == nil || !*out.Decision {
		t.Fatalf("join outcome = %+v", out)
	}

	update := signedRecord(t, carol, identity.KindUpdateAddress, contract, `{"node":"http://moved.example"}`, ts)
	if out := a.apply(t, update); out.Decision == nil || !*out.Decision || out.Value != true {
		t.Fatalf("update outcome = %+v", out)
	}
	p, _ := partners.Document(identity.Address(carol).Hex()).Fields()
	if p["address"] != "http://moved.example" || p["nodeKey"] != identity.Address(nodeKey).Hex() || p["profile"] != "p" {
		t.Fatalf("partner after the update = %v", p)
	}

	refused := signedRecord(t, stranger, identity.KindUpdateAddress, contract, `{"node":"http://evil.example"}`, ts)
	if out := a.apply(t, refused); out.Decision == nil || *out.Decision {
		t.Fatalf("a stranger's update outcome = %+v", out)
	}
	if ok, _ := partners.Has(identity.Address(stranger).Hex()); ok {
		t.Fatal("a stranger's update made it a partner")
	}
}

// The body names a node and nothing else; a node may not sign it.
func TestUpdateAddressBody(t *testing.T) {
	key := newKey(t)
	tx := identity.Transaction{Kind: identity.KindUpdateAddress, Contract: contract, Agent: identity.Address(key), Nonce: "n", Body: `{}`}
	stx, _ := identity.SignTx(tx, identity.Secp256k1Signer{Key: key})
	if _, err := stx.Verify(); err == nil {
		t.Fatal("an update without a node was accepted")
	}
	tx.Contract = ""
	tx.Body = `{"node":"http://moved.example"}`
	stx, _ = identity.SignTx(tx, identity.Secp256k1Signer{Key: key})
	if _, err := stx.Verify(); err == nil {
		t.Fatal("an update without a contract was accepted")
	}
	g := identity.Grant{Agent: identity.Address(key), NodeKey: identity.Address(newKey(t)), SourceHash: ethcommon.HexToHash(testSourceHash),
		Kind: identity.KindUpdateAddress, Nonce: "n"}
	if err := identity.VerifyGrant(&identity.Certificate{Grant: g}); err == nil || !strings.Contains(err.Error(), "update_address") {
		t.Fatal("a grant for an address update was accepted")
	}
}

// The Club contract decides: only invited agents join.
func TestMembershipPolicies(t *testing.T) {
	owner, bob, carol := newKey(t), newKey(t), newKey(t)
	bin, _ := os.ReadFile("../testdata/Club.bin")
	club := abisOf(t, "../testdata/Club.abi", "Club.sol:Club")
	doc := common.NewMemoryDocument(map[string]any{
		common.KeyPID: identity.Address(owner).Hex(), common.KeyAddress: "http://owner.example",
		common.KeyCode: strings.TrimSpace(string(bin)), KeySource: testSource,
		common.KeyMembership: []any{identity.ApprovePartner},
	})
	a := &agent{me: alice, doc: doc, db: rawdb.NewMemoryDatabase(), ledger: &MemoryLedger{}}
	a.exec = NewContractExecution(a.doc, contract, alice, a.db, a.ledger)
	if ok, err := a.exec.Create(Record{Action: ActionDeployContract, Timestamp: createdAt}); err != nil || !ok {
		t.Fatalf("Create = %v, %v", ok, err)
	}
	ts := "20240102030500000000"
	invite := signedRecord(t, owner, identity.KindCall, contract,
		callBody(t, club, "invite", fmt.Sprintf(`{"who":%q}`, identity.Address(bob).Hex())), ts)
	if out := a.apply(t, invite); out.Err != nil {
		t.Fatalf("invite: %v", out.Err)
	}

	for _, tc := range []struct {
		name string
		key  *ecdsa.PrivateKey
		want bool
	}{{"uninvited carol", carol, false}, {"invited bob", bob, true}} {
		out := a.apply(t, signedRecord(t, tc.key, identity.KindJoin, contract, joinBody(newKey(t)), ts))
		if out.Decision == nil || *out.Decision != tc.want {
			t.Errorf("%s joins: %+v, want %v", tc.name, out, tc.want)
		}
	}
}

func TestReloadAfterRestart(t *testing.T) {
	a := newAgent(t, alice)
	if _, err := a.exec.Call(writeRecord(t, bob, "setValue", `{"value": 3}`, "20240102030500000000"), true); err != nil {
		t.Fatal(err)
	}
	root := a.exec.State().Root()
	// As navigator.get_contract does: a new ContractExecution, then Run.
	reloaded := NewContractExecution(a.doc, contract, alice, a.db, a.ledger)
	if err := reloaded.Run(); err != nil {
		t.Fatal(err)
	}
	if reloaded.State().Root() != root {
		t.Fatalf("root after reload = %s, want %s", reloaded.State().Root(), root)
	}
	res, err := reloaded.Call(viewRecord(t, alice, "counter", `{}`), false)
	if err != nil || decoded(t, registryABIs(t), "counter", res.Value) != "8" {
		t.Fatalf("counter after reload = %v, %v; want 8 (constructor must not rerun)", res.Value, err)
	}
}

func TestContractsDoNotShareState(t *testing.T) {
	db := rawdb.NewMemoryDatabase()
	open := func(hash string) *ContractExecution {
		doc := common.NewMemoryDocument(deployMessage(t))
		c := NewContractExecution(doc, hash, alice, db, &MemoryLedger{})
		if _, err := c.Create(Record{Agent: alice, Timestamp: createdAt}); err != nil {
			t.Fatal(err)
		}
		return c
	}
	c1, c2 := open("contract-1"), open("contract-2")
	if _, err := c1.Call(writeRecord(t, bob, "setValue", `{"value": 1}`, "20240102030500000000"), true); err != nil {
		t.Fatal(err)
	}
	res, err := c2.Call(viewRecord(t, bob, "counter", `{}`), false)
	if err != nil || decoded(t, registryABIs(t), "counter", res.Value) != "7" {
		t.Fatalf("contract-2 counter = %v, %v; want 7", res.Value, err)
	}
	if c1.State().Root() == c2.State().Root() {
		t.Fatal("roots are equal after a write to only one contract")
	}
}

// The whole stack on Pebble: documents, ledger and EVM state in one store,
// surviving a close and reopen of the database.
func TestPebbleEndToEndAcrossRestart(t *testing.T) {
	dir := t.TempDir()
	open := func() (ethdb.Database, common.Document, *common.ContractLedger) {
		db, err := common.OpenPebble(dir)
		if err != nil {
			t.Fatal(err)
		}
		agentDoc := common.NewKVStore(db).Collection("agents").Document(alice)
		doc := agentDoc.GetSubCollection("contracts").Document(contract)
		return db, doc, common.NewBlockChain(db, alice).Contract(contract)
	}

	db, doc, ledger := open()
	if err := doc.Update(deployMessage(t)); err != nil { // as deploy_contract stores the message
		t.Fatal(err)
	}
	c := NewContractExecution(doc, contract, alice, db, ChainLedger{ledger})
	if ok, err := c.Create(Record{Agent: alice, Timestamp: createdAt, HashCode: contract}); err != nil || !ok {
		t.Fatalf("Create = %v, %v", ok, err)
	}
	res, err := c.Call(writeRecord(t, bob, "setValue", `{"value": "12345678901234567890"}`, "20240102030500000000"), true)
	if err != nil {
		t.Fatal(err)
	}
	root := res.StateRoot
	res, err = c.Call(writeRecord(t, alice, "setThenFail", `{"value": 1}`, "20240102030600000000"), true)
	if !errors.Is(err, vm.ErrExecutionReverted) || res.StateRoot != root {
		t.Fatalf("reverting write: %v, root %s", err, res.StateRoot)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}

	db, doc, ledger = open()
	defer db.Close()
	c = NewContractExecution(doc, contract, alice, db, ChainLedger{ledger})
	if err := c.Run(); err != nil {
		t.Fatalf("Run after restart: %v", err)
	}
	if c.State().Root() != root || c.State().BlockNumber() != 3 {
		t.Fatalf("after restart: root %s block %d, want %s block 3 (= ledger length)", c.State().Root(), c.State().BlockNumber(), root)
	}
	got, err := c.Call(viewRecord(t, bob, "getValue", fmt.Sprintf(`{"who": %q}`, common.AgentAddress(bob).Hex())), false)
	if err != nil || decoded(t, registryABIs(t), "getValue", got.Value) != "12345678901234567890" {
		t.Fatalf("getValue after restart = %v, %v", got.Value, err)
	}
	if ok, err := doc.GetSubCollection(PartnersCollection).Has(alice); err != nil || !ok {
		t.Fatalf("creator partner after restart: %v, %v", ok, err)
	}
	if n, err := ledger.Len(); err != nil || n != 3 {
		t.Fatalf("ledger length after restart = %d, %v; want 3 (deploy, write, reverted write)", n, err)
	}
	first, _, _ := ledger.Get(1)
	if r, err := DecodeRecord(first); err != nil || r.HashCode != contract {
		t.Fatalf("first ledger record = %s, %v", first, err)
	}
}

// Guests: a contract takes them only through approve_guest, and execution
// refuses calls from anyone who is neither a partner nor a guest.
func TestGuests(t *testing.T) {
	owner, guest, stranger := newKey(t), newKey(t), newKey(t)
	bin, _ := os.ReadFile("../examples/build/Chat.bin")
	chat := abisOf(t, "../examples/build/Chat.abi", "Chat.sol:Chat")
	doc := common.NewMemoryDocument(map[string]any{
		common.KeyPID: identity.Address(owner).Hex(), common.KeyAddress: "http://owner.example",
		common.KeyCode: strings.TrimSpace(string(bin)), KeySource: testSource,
		common.KeyArgs:       constructorArgs(t, "../examples/build/Chat.abi", `{"initialTopic": "lunch"}`),
		common.KeyMembership: []any{identity.ApproveGuest},
	})
	a := &agent{me: alice, doc: doc, db: rawdb.NewMemoryDatabase(), ledger: &MemoryLedger{}}
	a.exec = NewContractExecution(a.doc, contract, alice, a.db, a.ledger)
	if ok, err := a.exec.Create(Record{Action: ActionDeployContract, Timestamp: createdAt}); err != nil || !ok {
		t.Fatalf("Create = %v, %v", ok, err)
	}
	ts := "20240102030500000000"
	post := func(key *ecdsa.PrivateKey) Outcome {
		return a.apply(t, signedRecord(t, key, identity.KindCall, contract, callBody(t, chat, "post", `{"text":"hi"}`), ts))
	}
	if out := post(stranger); !errors.Is(out.Err, ErrNotPartner) {
		t.Fatalf("a stranger's call: %+v", out)
	}
	guestNode := newKey(t)
	join := signedRecord(t, guest, identity.KindJoin, contract, fmt.Sprintf(
		`{"node":"http://guest.example","nodeKey":%q,"guest":true,"host":%q,"sourceHash":%q}`,
		identity.Address(guestNode).Hex(), identity.Address(owner).Hex(), testSourceHash), ts)
	if out := a.apply(t, join); out.Decision == nil || !*out.Decision {
		t.Fatalf("guest join: %+v", out)
	}
	p, _ := a.doc.GetSubCollection(PartnersCollection).Document(identity.Address(guest).Hex()).Fields()
	if p["role"] != RoleGuest || p["nodeKey"] != identity.Address(guestNode).Hex() {
		t.Fatalf("guest = %v", p)
	}
	if out := post(guest); out.Err != nil || fmt.Sprint(decoded(t, chat, "post", out.Value)) != "0" {
		t.Fatalf("the guest's call: %+v", out)
	}
	leave := signedRecord(t, guest, identity.KindLeave, contract, `{}`, ts)
	if out := a.apply(t, leave); out.Decision == nil || !*out.Decision {
		t.Fatalf("guest leave: %+v", out)
	}
	if out := post(guest); !errors.Is(out.Err, ErrNotPartner) {
		t.Fatalf("a call after leaving: %+v", out)
	}

	// Without approve_guest, a guest's join is refused.
	b := newAgent(t, alice)
	if out := b.apply(t, signedRecord(t, guest, identity.KindJoin, contract, fmt.Sprintf(
		`{"node":"http://guest.example","nodeKey":%q,"guest":true,"host":%q,"sourceHash":%q}`,
		identity.Address(guestNode).Hex(), identity.Address(owner).Hex(), testSourceHash), ts)); out.Decision == nil || *out.Decision {
		t.Fatalf("guest join without approve_guest: %+v", out)
	}
}

// A join names the source its agent read: another source is refused, before
// the contract is asked. An accepted join records where it left the contract.
func TestJoinNamesTheSource(t *testing.T) {
	a := newAgent(t, alice)
	carol, dave := newKey(t), newKey(t)
	ts := "20240102030500000000"
	other := fmt.Sprintf(`{"node":"http://node.example","nodeKey":%q,"sourceHash":%q}`,
		identity.Address(newKey(t)).Hex(), identity.SourceHash(identity.Sources{"Other.sol": "another source"}).Hex())
	if out := a.apply(t, signedRecord(t, dave, identity.KindJoin, contract, other, ts)); out.Decision == nil || *out.Decision {
		t.Fatalf("a join for another source: %+v", out)
	}
	if ok, _ := a.doc.GetSubCollection(PartnersCollection).Has(identity.Address(dave).Hex()); ok {
		t.Fatal("dave was added")
	}
	join := signedRecord(t, carol, identity.KindJoin, contract, joinBody(newKey(t)), ts)
	if out := a.apply(t, join); out.Decision == nil || !*out.Decision {
		t.Fatalf("a join for the source: %+v", out)
	}
	p, ok := a.doc.Get(KeyChangePrefix + join.HashCode)
	raw, _ := json.Marshal(p)
	var cp changePoint
	if err := json.Unmarshal(raw, &cp); !ok || err != nil || cp.Index == 0 || cp.StateRoot != a.exec.State().Root().Hex() {
		t.Fatalf("change point = %+v", p)
	}
}

// ReplayRoot runs a history on a scratch copy: the same state root as the
// node that applied it.
func TestReplayRoot(t *testing.T) {
	out := newRecordingOutput()
	n := newNavigator(t, rawdb.NewMemoryDatabase(), out)
	deployed(t, n, out)
	for i := uint64(2); i <= 4; i++ {
		mustSubmit(t, n, indexed(writeRecord(t, bob, "setValue", fmt.Sprintf(`{"value": %d}`, i), "20240102030500000000"), i))
	}
	out.wait(t, 5)
	entries, err := n.Ledger(alice, contract, 0)
	if err != nil {
		t.Fatal(err)
	}
	records := make([]Record, len(entries))
	for i, e := range entries {
		if records[i], err = DecodeRecord(e.Record); err != nil {
			t.Fatal(err)
		}
	}
	_, want, _ := n.Progress(alice, contract)
	if got, err := ReplayRoot(alice, contract, records); err != nil || got != want {
		t.Fatalf("ReplayRoot = %s, %v; want %s", got, err, want)
	}
	if _, err := ReplayRoot(alice, contract, records[1:]); err == nil {
		t.Fatal("a history without its deploy replayed")
	}
}
