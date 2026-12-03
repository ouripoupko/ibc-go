package node

import (
	"bufio"
	"bytes"
	"context"
	"crypto/ecdsa"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strings"
	"testing"
	"time"

	ethcommon "github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/common/hexutil"
	"github.com/ethereum/go-ethereum/core/rawdb"
	"github.com/ethereum/go-ethereum/crypto"

	"github.com/ouripoupko/ibc-go/common"
	"github.com/ouripoupko/ibc-go/compiler"
	"github.com/ouripoupko/ibc-go/consensus"
	"github.com/ouripoupko/ibc-go/identity"
)

// checkSource stands in for compiling a joined contract's source.
func checkSource(check, reason string) consensus.CheckSource {
	return func(context.Context, identity.Sources, json.RawMessage, compiler.Claim) (string, string) {
		return check, reason
	}
}

// testCompiler is the compiler a test deploy names.
var testCompiler = map[string]any{"version": "0.8.38+commit.1835d247.Linux.g++", "settings": compiler.Settings}

// testNode is a node behind a real HTTP server.
type testNode struct {
	*Node
	URL string
}

func startNode(t *testing.T, cfg Config) *testNode {
	t.Helper()
	if cfg.DB == nil && cfg.DataDir == "" {
		cfg.DB = rawdb.NewMemoryDatabase()
	}
	if cfg.CheckSource == nil {
		cfg.CheckSource = checkSource(compiler.Verified, "")
	}
	n, err := New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(n.Handler())
	t.Cleanup(srv.Close)
	t.Cleanup(func() { _ = n.Close() }) // runs first: ends the event streams
	return &testNode{Node: n, URL: srv.URL}
}

// call is the JS ibc() helper from blockchain-api.md.
func call(t *testing.T, base, verb, identity, action, contract, method string, body any) any {
	t.Helper()
	path := strings.Join(nonEmpty(identity, contract, method), "/")
	var rdr io.Reader
	if body != nil {
		raw, _ := json.Marshal(body)
		rdr = bytes.NewReader(raw)
	}
	req, _ := http.NewRequest(verb, base+"/ibc/app/"+path+"?action="+action, rdr)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("%s %s: status %s", verb, action, resp.Status)
	}
	if resp.Header.Get("Access-Control-Allow-Origin") != "*" {
		t.Errorf("%s %s: missing CORS header", verb, action)
	}
	dec := json.NewDecoder(resp.Body)
	dec.UseNumber()
	var out any
	if err := dec.Decode(&out); err != nil {
		t.Fatalf("%s %s: %v", verb, action, err)
	}
	return out
}

func nonEmpty(parts ...string) []string {
	var out []string
	for _, p := range parts {
		if p != "" {
			out = append(out, p)
		}
	}
	return out
}

// stream is an SSE client.
type stream struct {
	events chan map[string]any
	body   io.Closer
}

// openStream opens the event stream of each (user, contract) pair; an empty
// contract means all of the user's contracts.
func openStream(t *testing.T, base string, pairs ...any) *stream {
	t.Helper()
	q := url.Values{}
	for i := 0; i+1 < len(pairs); i += 2 {
		u, contract := pairs[i].(*user), pairs[i+1].(string)
		q.Add("auth", u.auth(t, "stream", u.id, contract, nil))
	}
	resp, err := http.Get(base + "/stream?" + q.Encode())
	if err != nil {
		t.Fatal(err)
	}
	if ct := resp.Header.Get("Content-Type"); ct != "text/event-stream" {
		t.Fatalf("stream content type %q", ct)
	}
	s := &stream{events: make(chan map[string]any, 100), body: resp.Body}
	connected := make(chan struct{})
	go func() {
		defer close(s.events)
		sc := bufio.NewScanner(resp.Body)
		first := true
		for sc.Scan() {
			data, ok := strings.CutPrefix(sc.Text(), "data: ")
			if !ok {
				continue
			}
			if first {
				close(connected) // the initial keep-alive: we are subscribed
				first = false
			}
			if data == "" {
				continue
			}
			dec := json.NewDecoder(strings.NewReader(data))
			dec.UseNumber()
			var ev map[string]any
			if dec.Decode(&ev) == nil {
				s.events <- ev
			}
		}
	}()
	t.Cleanup(func() { resp.Body.Close() })
	select {
	case <-connected:
	case <-time.After(5 * time.Second):
		t.Fatal("stream did not connect")
	}
	return s
}

// waitFor returns the event answering request.
func (s *stream) waitFor(t *testing.T, request any) map[string]any {
	t.Helper()
	timeout := time.After(20 * time.Second)
	for {
		select {
		case ev, ok := <-s.events:
			if !ok {
				t.Fatalf("stream closed while waiting for %v", request)
			}
			if ev["request"] == request {
				return ev
			}
		case <-timeout:
			t.Fatalf("no event for request %v", request)
		}
	}
}

// waitAction returns the next event with the given action.
func (s *stream) waitAction(t *testing.T, action string) map[string]any {
	t.Helper()
	timeout := time.After(20 * time.Second)
	for {
		select {
		case ev, ok := <-s.events:
			if !ok {
				t.Fatalf("stream closed while waiting for %s", action)
			}
			if ev["action"] == action {
				return ev
			}
		case <-timeout:
			t.Fatalf("no %s event", action)
		}
	}
}

// user is an agent's owner, with the key a phone would hold: a root passkey
// on the node's domain, which signs everything the user approves. (The
// browser test uses real WebAuthn; this one is simulated.)
type user struct {
	root       identity.WebAuthnSigner
	credential []byte // the root passkey's credential id
	addr       ethcommon.Address
	id         string // the agent id: the root key's address
}

func newUser(t *testing.T) *user {
	t.Helper()
	rootKey, err := identity.NewP256Key()
	if err != nil {
		t.Fatal(err)
	}
	addr, _ := identity.AddressOf(identity.PublicKey(rootKey))
	return &user{root: identity.WebAuthnSigner{Key: rootKey, RPID: "localhost"},
		credential: []byte(identity.NewNonce()), addr: addr, id: addr.Hex()}
}

// connectApp records u's consent on n for an app's key: for contracts of
// codeHash, reads without asking if read, and the functions n may sign
// silently, with the grant for n signed by u's root.
func (u *user) connectApp(t *testing.T, n *testNode, appKey *ecdsa.PrivateKey, codeHash ethcommon.Hash, read bool, functions ...string) any {
	t.Helper()
	return u.permit(t, n, identity.Consent{Agent: u.addr, App: "https://app.example", AppKey: identity.PublicKey(appKey),
		SourceHash: codeHash, Read: read, Functions: functions, Nonce: identity.NewNonce()})
}

// permit records u's consent on n, with the grants it needs for n, signed by
// u's root with one signature.
func (u *user) permit(t *testing.T, n *testNode, c identity.Consent) any {
	t.Helper()
	consent, grants, err := identity.SignPermission(c, ethcommon.HexToAddress(n.NodeKey()), u.root)
	if err != nil {
		t.Fatal(err)
	}
	return call(t, n.URL, "PUT", u.id, "register_app", "", "", map[string]any{"consent": consent, "grants": grants})
}

// register registers the user's agent on n, authorizing n's key.
func (u *user) register(t *testing.T, n *testNode, events *stream) {
	t.Helper()
	info := call(t, n.URL, "GET", "", "node_info", "", "", nil).(map[string]any)
	sr, err := identity.SignRegistration(identity.Registration{Agent: u.addr, Node: n.URL,
		NodeKey: ethcommon.HexToAddress(info["nodeKey"].(string)), Credential: u.credential, Nonce: identity.NewNonce()}, u.root)
	if err != nil {
		t.Fatal(err)
	}
	ack := call(t, n.URL, "PUT", u.id, "register_agent", "", "", sr)
	if ev := events.waitFor(t, ack); ev["reply"] != true {
		t.Fatalf("register event = %v", ev)
	}
}

// query signs a query for action on target's copy of contract, with u's
// write key; body, if not nil, is marshalled to the JSON body string.
func (u *user) query(t *testing.T, action, target, contract string, body any) identity.SignedQuery {
	t.Helper()
	return u.queryWith(t, u.root, action, target, contract, body)
}

// queryWith signs a query with the given key of u.
func (u *user) queryWith(t *testing.T, key identity.KeySigner, action, target, contract string, body any) identity.SignedQuery {
	t.Helper()
	raw := ""
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			t.Fatal(err)
		}
		raw = string(b)
	}
	sq, err := identity.SignQuery(identity.Query{Agent: u.addr, Action: action, Target: target,
		Contract: contract, Body: raw, Time: uint64(time.Now().Unix()), Nonce: identity.NewNonce()}, key)
	if err != nil {
		t.Fatal(err)
	}
	return sq
}

// auth is a signed query as the JSON of an auth URL parameter.
func (u *user) auth(t *testing.T, action, target, contract string, body any) string {
	t.Helper()
	raw, _ := json.Marshal(u.query(t, action, target, contract, body))
	return string(raw)
}

// get makes a signed GET (get_contract, get_contracts) for u's own agent.
func (u *user) get(t *testing.T, n *testNode, action, contract string) any {
	t.Helper()
	return getAuth(t, n.URL, u.id, action, contract, u.auth(t, action, u.id, contract, nil))
}

func getAuth(t *testing.T, base, agent, action, contract, auth string) any {
	t.Helper()
	path := strings.Join(nonEmpty(agent, contract), "/")
	resp, err := http.Get(base + "/ibc/app/" + path + "?" + url.Values{"action": {action}, "auth": {auth}}.Encode())
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	dec := json.NewDecoder(resp.Body)
	dec.UseNumber()
	var out any
	if err := dec.Decode(&out); err != nil {
		t.Fatalf("GET %s: %v", action, err)
	}
	return out
}

// sign signs a transaction; body is marshalled to the JSON body string. The
// pointers and the source hash come from u's node n (get_frontier), as the
// node's page takes them.
func (u *user) sign(t *testing.T, n *testNode, kind, contract string, body any) identity.SignedTx {
	t.Helper()
	raw, err := json.Marshal(body)
	if err != nil {
		t.Fatal(err)
	}
	var f struct {
		AgentPointers    []ethcommon.Hash `json:"agentPointers"`
		ContractPointers []ethcommon.Hash `json:"contractPointers"`
		SourceHash       ethcommon.Hash   `json:"sourceHash"`
	}
	reply, _ := json.Marshal(u.get(t, n, "get_frontier", contract))
	_ = json.Unmarshal(reply, &f) // an agent the node does not know gets no pointers
	stx, err := identity.SignTx(identity.Transaction{Contract: contract, Kind: kind, Agent: u.addr,
		Nonce: identity.NewNonce(), Body: string(raw), AgentPointers: f.AgentPointers,
		ContractPointers: f.ContractPointers, SourceHash: f.SourceHash}, u.root)
	if err != nil {
		t.Fatal(err)
	}
	return stx
}

// readSource is a test contract's Solidity source: its one file.
func readSource(t *testing.T, name string) identity.Sources {
	t.Helper()
	src, err := os.ReadFile("../testdata/" + name + ".sol")
	if err != nil {
		t.Fatal(err)
	}
	return identity.Sources{name + ".sol": string(src)}
}

// compiled is a compiled test contract, as a deploy carries it.
type compiled struct {
	key        string // its name in the source: "Name.sol:Name"
	code       string
	abis       map[string]json.RawMessage
	set        *common.ABISet
	membership []string
}

func readTestdata(t *testing.T, name string) compiled {
	t.Helper()
	bin, err := os.ReadFile("../testdata/" + name + ".bin")
	if err != nil {
		t.Fatal(err)
	}
	c := compiled{key: name + ".sol:" + name, code: strings.TrimSpace(string(bin))}
	if raw, err := os.ReadFile("../testdata/" + name + ".abis.json"); err == nil {
		// A source of several contracts: their ABIs, by name.
		if err := json.Unmarshal(raw, &c.abis); err != nil {
			t.Fatal(err)
		}
	} else {
		abiJSON, err := os.ReadFile("../testdata/" + name + ".abi")
		if err != nil {
			t.Fatal(err)
		}
		c.abis = map[string]json.RawMessage{c.key: abiJSON}
	}
	if c.set, err = common.NewABISet(c.abis); err != nil {
		t.Fatal(err)
	}
	root, _ := c.set.Contract(c.key)
	for _, f := range identity.MembershipFunctions {
		for _, m := range root.Methods {
			if m.Sig == identity.MembershipSignature(f) {
				c.membership = append(c.membership, f)
			}
		}
	}
	return c
}

// args encodes the root contract's constructor arguments.
func (c compiled) args(t *testing.T, values map[string]any) string {
	t.Helper()
	if values == nil {
		values = map[string]any{}
	}
	item, _ := json.Marshal(abiItem(t, c, "constructor"))
	packed, err := common.EncodeItem(item, values)
	if err != nil {
		t.Fatal(err)
	}
	return hexutil.Encode(packed)
}

// abiItem is the first item of the root contract's ABI of this type.
func abiItem(t *testing.T, c compiled, typ string) map[string]any {
	t.Helper()
	var items []map[string]any
	if err := json.Unmarshal(c.abis[c.key], &items); err != nil {
		t.Fatal(err)
	}
	for _, item := range items {
		if item["type"] == typ {
			return item
		}
	}
	return map[string]any{"type": typ, "inputs": []any{}}
}

// calldata is the calldata of a call of a test contract's function.
func calldata(t *testing.T, name, method string, values map[string]any) string {
	t.Helper()
	f, err := readTestdata(t, name).set.Function(method)
	if err != nil {
		t.Fatal(err)
	}
	if values == nil {
		values = map[string]any{}
	}
	data, err := f.Encode(values)
	if err != nil {
		t.Fatal(err)
	}
	return hexutil.Encode(data)
}

// callTx is a Registry call transaction's body.
func callTx(t *testing.T, method string, values map[string]any) map[string]any {
	return map[string]any{"data": calldata(t, "Registry", method, values)}
}

// deploy deploys a test contract from u on n and waits until it is live.
func (u *user) deploy(t *testing.T, n *testNode, events *stream, name, protocol string, ctor map[string]any) string {
	t.Helper()
	return u.deployWith(t, n, events, name, readSource(t, name), protocol, ctor)
}

// deployWith deploys a test contract's code, saying its source is source.
func (u *user) deployWith(t *testing.T, n *testNode, events *stream, name string, source identity.Sources, protocol string, ctor map[string]any) string {
	t.Helper()
	c := readTestdata(t, name)
	stx := u.sign(t, n, identity.KindDeploy, "", map[string]any{
		"name": "my-" + name, "contract": c.key, "protocol": protocol, "default_app": "https://app.example",
		"profile": "", "code": c.code, "args": c.args(t, ctor), "abis": c.abis, "membership": c.membership,
		"node": n.URL, "nodeKey": n.NodeKey(), "source": source, "compiler": testCompiler,
	})
	id := call(t, n.URL, "PUT", u.id, "deploy_contract", "", "", stx)
	contractID, ok := id.(string)
	if !ok {
		t.Fatalf("deploy_contract replied %v", id)
	}
	if ev := events.waitFor(t, contractID); ev["reply"] != true {
		t.Fatalf("deploy event = %v", ev)
	}
	return contractID
}

// write sends a call of a Registry function and returns its outcome event.
func (u *user) write(t *testing.T, n *testNode, events *stream, contract, method string, values map[string]any) map[string]any {
	t.Helper()
	stx := u.sign(t, n, identity.KindCall, contract, callTx(t, method, values))
	id := call(t, n.URL, "POST", u.id, "contract_write", contract, method, stx)
	if _, ok := id.(string); !ok {
		t.Fatalf("contract_write replied %v", id)
	}
	return events.waitFor(t, id)
}

// read reads owner's copy of a contract on n, signed by u.
func (u *user) readAs(t *testing.T, n *testNode, owner, contract, method string, values map[string]any) any {
	t.Helper()
	if values == nil {
		values = map[string]any{}
	}
	return call(t, n.URL, "POST", owner, "contract_read", contract, method,
		u.query(t, "contract_read", owner, contract, map[string]any{"method": method, "values": values}))
}

func (u *user) read(t *testing.T, n *testNode, contract, method string, values map[string]any) any {
	t.Helper()
	return u.readAs(t, n, u.id, contract, method, values)
}

// join asks member (on memberNode) to let u join, from u's node n: a
// contract of the test contract name.
func (u *user) join(t *testing.T, n, memberNode *testNode, member *user, contract, name string) any {
	t.Helper()
	stx := u.sign(t, n, identity.KindJoin, contract, map[string]any{"node": n.URL, "nodeKey": n.NodeKey(), "profile": "",
		"sourceHash": identity.SourceHash(readSource(t, name)).Hex()})
	body := map[string]any{"tx": stx.Tx, "signature": stx.Signature,
		"partner": map[string]any{"address": memberNode.URL, "agent": member.id}}
	return call(t, n.URL, "PUT", u.id, "join_contract", "", "", body)
}

// The client API on one node: registration, deploy, writes, reads.
func TestClientAPI(t *testing.T) {
	a := startNode(t, Config{})
	alice := newUser(t)

	if got := call(t, a.URL, "GET", alice.id, "is_exist_agent", "", "", nil); got != false {
		t.Fatalf("is_exist_agent before register = %v", got)
	}
	events := openStream(t, a.URL, alice, "")
	alice.register(t, a, events)
	if got := call(t, a.URL, "GET", strings.ToLower(alice.id), "is_exist_agent", "", "", nil); got != true {
		t.Fatalf("is_exist_agent (lower-case address) after register = %v", got)
	}

	cid := alice.deploy(t, a, events, "Registry", "", map[string]any{"initialName": "registry", "start": 7})
	if ev := alice.write(t, a, events, cid, "setValue", map[string]any{"value": 42}); ev["reply"] != "8" || ev["state_root"] == "" {
		t.Fatalf("write event = %v", ev)
	}
	if got := alice.read(t, a, cid, "getValue", map[string]any{"who": alice.id}); got != "42" {
		t.Fatalf("contract_read getValue = %v", got)
	}
	// msg.sender is the agent's own address.
	info := alice.read(t, a, cid, "info", nil).([]any)
	if info[3] != alice.id {
		t.Fatalf("msg.sender = %v, want %s", info[3], alice.id)
	}
	if ev := alice.write(t, a, events, cid, "setThenFail", map[string]any{"value": 1}); ev["reply"] != "execution reverted: setThenFail: rejected" {
		t.Fatalf("revert event = %v", ev)
	}
	if got := alice.read(t, a, "missing", "counter", nil); fmt.Sprint(got) != "map[message:no such contract]" {
		t.Fatalf("contract_read missing contract = %v", got)
	}

	// A forged transaction and a transaction sent as someone else are refused.
	forged := alice.sign(t, a, identity.KindCall, cid, callTx(t, "setValue", map[string]any{"value": 1}))
	forged.Tx.Nonce = "changed"
	if got := call(t, a.URL, "POST", alice.id, "contract_write", cid, "setValue", forged); !strings.Contains(fmt.Sprint(got), "signature") {
		t.Fatalf("forged transaction: %v", got)
	}
	mallory := newUser(t)
	honest := alice.sign(t, a, identity.KindCall, cid, callTx(t, "setValue", map[string]any{"value": 1}))
	if got := call(t, a.URL, "POST", mallory.id, "contract_write", cid, "setValue", honest); !strings.Contains(fmt.Sprint(got), "sent as") {
		t.Fatalf("transaction sent as another agent: %v", got)
	}

	one := alice.get(t, a, "get_contract", cid).(map[string]any)
	if one["id"] != cid || one["name"] != "my-Registry" || one["pid"] != alice.id || one["evm_address"] == nil {
		t.Fatalf("get_contract = %v", one)
	}
	if list := alice.get(t, a, "get_contracts", "").([]any); len(list) != 1 {
		t.Fatalf("get_contracts = %v", list)
	}
	// An unregistered agent cannot deploy.
	reg := readTestdata(t, "Registry")
	deploy := mallory.sign(t, a, identity.KindDeploy, "", map[string]any{"contract": reg.key, "code": reg.code, "abis": reg.abis,
		"args": reg.args(t, map[string]any{"initialName": "x", "start": 0}), "node": a.URL, "nodeKey": a.NodeKey(),
		"source": readSource(t, "Registry"), "compiler": testCompiler})
	if got := call(t, a.URL, "PUT", mallory.id, "deploy_contract", "", "", deploy); !strings.Contains(fmt.Sprint(got), "unknown agent") {
		t.Fatalf("deploy by an unregistered agent: %v", got)
	}
	if got := call(t, a.URL, "PUT", alice.id, "no_such_action", "", "", nil); !strings.Contains(fmt.Sprint(got), "unknown action") {
		t.Fatalf("unknown action = %v", got)
	}
}

func TestCORSPreflight(t *testing.T) {
	a := startNode(t, Config{})
	req, _ := http.NewRequest(http.MethodOptions, a.URL+"/ibc/app/alice?action=register_agent", nil)
	req.Header.Set("Origin", "https://app.example")
	req.Header.Set("Access-Control-Request-Method", "PUT")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusNoContent || resp.Header.Get("Access-Control-Allow-Origin") != "*" ||
		!strings.Contains(resp.Header.Get("Access-Control-Allow-Methods"), "PUT") {
		t.Fatalf("preflight: %s %v", resp.Status, resp.Header)
	}
}

// Bob, on another node, asks to join Alice's contract. Alice's node answers
// (not approved: approve_partner is a stub) and Bob's client hears it.
// Three agents on three nodes share a contract: two join, everyone writes,
// and every node reaches the same state.
func TestPartnersShareAContract(t *testing.T) {
	nodes := []*testNode{startNode(t, Config{}), startNode(t, Config{}), startNode(t, Config{})}
	users := []*user{newUser(t), newUser(t), newUser(t)}
	var events []*stream
	for i, u := range users {
		events = append(events, openStream(t, nodes[i].URL, u, ""))
		u.register(t, nodes[i], events[i])
	}
	alice, bob, carol := users[0], users[1], users[2]
	cid := alice.deploy(t, nodes[0], events[0], "Registry", "", map[string]any{"initialName": "shared", "start": 0})
	alice.write(t, nodes[0], events[0], cid, "setValue", map[string]any{"value": 1})

	// bob joins through alice; carol joins through bob.
	if id, ok := bob.join(t, nodes[1], nodes[0], alice, cid, "Registry").(string); !ok || len(id) != 66 {
		t.Fatalf("bob's join_contract replied %v", id)
	}
	if ev := events[1].waitAction(t, "join_contract"); ev["reply"] != true {
		t.Fatalf("bob's join event = %v", ev)
	}
	// A newcomer's first write is ordered without anyone else writing.
	if ev := bob.write(t, nodes[1], events[1], cid, "setValue", map[string]any{"value": 2}); ev["reply"] != "2" {
		t.Fatalf("bob's first write = %v", ev)
	}
	if id, ok := carol.join(t, nodes[2], nodes[1], bob, cid, "Registry").(string); !ok || len(id) != 66 {
		t.Fatalf("carol's join_contract replied %v", id)
	}
	if ev := events[2].waitAction(t, "join_contract"); ev["reply"] != true {
		t.Fatalf("carol's join event = %v", ev)
	}

	// Everyone writes, at the same time.
	done := make(chan map[string]any, 3)
	for i, u := range users {
		go func() { done <- u.write(t, nodes[i], events[i], cid, "setValue", map[string]any{"value": 10 + i}) }()
	}
	for range users {
		if ev := <-done; ev["action"] != "contract_write" {
			t.Fatalf("write event = %v", ev)
		}
	}
	// Every node agrees on every value and on the state root.
	deadline := time.Now().Add(15 * time.Second)
	for {
		var roots []any
		agree := true
		for i, n := range nodes {
			c := users[i].get(t, n, "get_contract", cid).(map[string]any)
			roots = append(roots, c["state_root"])
			if users[i].read(t, n, cid, "counter", nil) != "5" {
				agree = false
			}
		}
		if agree && roots[0] == roots[1] && roots[1] == roots[2] {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("nodes did not converge: roots %v", roots)
		}
		time.Sleep(50 * time.Millisecond)
	}
	for i, n := range nodes {
		for j, u := range users {
			if got := users[i].read(t, n, cid, "getValue", map[string]any{"who": u.id}); got != fmt.Sprint(10+j) {
				t.Errorf("node %d: value of user %d = %v", i, j, got)
			}
		}
	}
}

// Reads, contract details and streams need a signed query; node messages
// need a node's signature, and only members' nodes are answered.
func TestSignatures(t *testing.T) {
	a := startNode(t, Config{})
	alice, bob := newUser(t), newUser(t)
	events := openStream(t, a.URL, alice, "")
	alice.register(t, a, events)
	cid := alice.deploy(t, a, events, "Registry", "", map[string]any{"initialName": "q", "start": 0})
	refused := func(what string, got any, want string) {
		t.Helper()
		if !strings.Contains(fmt.Sprint(got), want) {
			t.Fatalf("%s: got %v, want an error with %q", what, got, want)
		}
	}
	readBody := map[string]any{"method": "counter", "values": map[string]any{}}

	refused("unsigned read", call(t, a.URL, "POST", alice.id, "contract_read", cid, "counter",
		map[string]any{"values": map[string]any{}}), "signed query")
	// An agent reads only its own copy: bob cannot read alice's.
	refused("bob reads alice's copy", bob.readAs(t, a, alice.id, cid, "counter", nil), "query for agent")
	sq := alice.query(t, "contract_read", alice.id, cid, readBody)
	if got := call(t, a.URL, "POST", alice.id, "contract_read", cid, "", sq); got != "0" {
		t.Fatalf("signed read = %v", got)
	}
	refused("replayed read", call(t, a.URL, "POST", alice.id, "contract_read", cid, "", sq), "already used")
	old := alice.query(t, "contract_read", alice.id, cid, readBody)
	old.Query.Time -= 120
	if old, _ = identity.SignQuery(old.Query, alice.root); true {
		refused("expired read", call(t, a.URL, "POST", alice.id, "contract_read", cid, "", old), "expired")
	}
	refused("read signed for another action", call(t, a.URL, "POST", alice.id, "contract_read", cid, "",
		alice.query(t, "get_contract", alice.id, cid, readBody)), "sent to contract_read")
	forged := alice.query(t, "contract_read", alice.id, cid, readBody)
	forged.Query.Body = `{"method":"info","values":{}}`
	refused("forged read", call(t, a.URL, "POST", alice.id, "contract_read", cid, "", forged), "signature")

	// Only the agent itself sees its contracts and its stream.
	refused("unsigned get_contracts", getAuth(t, a.URL, alice.id, "get_contracts", "", ""), "signed query")
	refused("bob lists alice's contracts", getAuth(t, a.URL, alice.id, "get_contracts", "",
		bob.auth(t, "get_contracts", alice.id, "", nil)), "query for agent")
	for _, auth := range []string{"", bob.auth(t, "stream", alice.id, "", nil)} {
		resp, err := http.Get(a.URL + "/stream?" + url.Values{"auth": {auth}}.Encode())
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		if resp.StatusCode != http.StatusUnauthorized {
			t.Fatalf("stream with auth %q: status %s", auth, resp.Status)
		}
	}

	// Node to node: an unsigned message is refused, and a signed one from a
	// node that serves no member is not answered.
	refused("unsigned a2a_consent", call(t, a.URL, "PUT", alice.id, "a2a_consent", cid, "",
		map[string]any{"msg": map[string]any{"type": "get_ledger"}}), "signature")
	stranger, _ := crypto.GenerateKey()
	msg := []byte(`{"type":"get_ledger"}`)
	now := uint64(time.Now().Unix())
	hash := crypto.Keccak256Hash([]byte(fmt.Sprintf("ibc a2a v1\n%s\n%s\n%d\n", alice.id, cid, now)), msg)
	sig, _ := identity.SignHash(hash, stranger)
	env := map[string]any{"msg": json.RawMessage(msg), "node": identity.Address(stranger).Hex(), "time": now,
		"signature": "0x" + fmt.Sprintf("%x", sig)}
	refused("get_ledger from a stranger's node", call(t, a.URL, "PUT", alice.id, "a2a_consent", cid, "", env),
		"serves no member")
}

// Apps the user connects: the node reads for them, and signs the calls the
// user allowed, under the user's grant, which partners check.
func TestApps(t *testing.T) {
	a, b := startNode(t, Config{}), startNode(t, Config{})
	alice, bob := newUser(t), newUser(t)
	ea, eb := openStream(t, a.URL, alice, ""), openStream(t, b.URL, bob, "")
	alice.register(t, a, ea)
	bob.register(t, b, eb)
	cid := alice.deploy(t, a, ea, "Registry", "", map[string]any{"initialName": "apps", "start": 0})
	bob.join(t, b, a, alice, cid, "Registry")
	if ev := eb.waitAction(t, "join_contract"); ev["reply"] != true {
		t.Fatalf("bob's join = %v", ev)
	}
	refused := func(what string, got any, want string) {
		t.Helper()
		if !strings.Contains(fmt.Sprint(got), want) {
			t.Fatalf("%s: got %v, want an error with %q", what, got, want)
		}
	}
	codeHash := identity.SourceHash(readSource(t, "Registry"))
	app, _ := identity.NewP256Key()
	appQuery := func(action string, body any) identity.SignedQuery {
		return alice.queryWith(t, identity.P256Signer{Key: app}, action, alice.id, cid, body)
	}
	write := func(value int) any {
		return call(t, a.URL, "POST", alice.id, "contract_write", cid, "setValue",
			appQuery("contract_write", map[string]any{"method": "setValue", "values": map[string]any{"value": value}}))
	}

	refused("an app alice did not connect", write(7), "nor an app it connected")
	if got := alice.connectApp(t, a, app, codeHash, true, "setValue(uint256)"); got != true {
		t.Fatalf("connect = %v", got)
	}
	// The node signs the app's call silently, under alice's grant; bob's node,
	// a partner, checks the grant and applies it.
	id, ok := write(7).(string)
	if !ok {
		t.Fatalf("silent write replied %v", id)
	}
	if ev := ea.waitFor(t, id); ev["reply"] != "1" {
		t.Fatalf("silent write = %v", ev)
	}
	deadline := time.Now().Add(15 * time.Second)
	for bob.read(t, b, cid, "getValue", map[string]any{"who": alice.id}) != "7" {
		if time.Now().After(deadline) {
			t.Fatal("bob's node did not apply the node-signed call")
		}
		time.Sleep(50 * time.Millisecond)
	}
	if got := call(t, a.URL, "POST", alice.id, "contract_read", cid, "", appQuery("contract_read",
		map[string]any{"method": "getValue", "values": map[string]any{"who": alice.id}})); got != "7" {
		t.Fatalf("app's silent read = %v", got)
	}
	refused("a function alice did not allow", call(t, a.URL, "POST", alice.id, "contract_write", cid, "setThenFail",
		appQuery("contract_write", map[string]any{"method": "setThenFail", "values": map[string]any{"value": 1}})), "needs your approval")

	// A node signing under a grant for other code: its transaction names
	// the grant's source, and partners refuse it in execution (the call is
	// recorded, and changes nothing).
	otherCode := identity.SourceHash(identity.Sources{"Other.sol": "another source"})
	wrong, _ := identity.CertifyGrant(identity.Grant{Agent: alice.addr, NodeKey: identity.Address(a.nodeKey),
		SourceHash: otherCode, Kind: identity.KindCall, Function: "setValue(uint256)", Nonce: "n"}, alice.root)
	stx, _ := identity.SignTx(identity.Transaction{Contract: cid, Kind: identity.KindCall, Agent: alice.addr, Nonce: "w",
		Body: `{"data":"` + calldata(t, "Registry", "setValue", map[string]any{"value": 99}) + `"}`, SourceHash: otherCode},
		identity.Secp256k1Signer{Key: a.nodeKey, Cert: wrong})
	wid := call(t, a.URL, "POST", alice.id, "contract_write", cid, "setValue", stx)
	if ev := ea.waitFor(t, wid); ev["reply"] != "the transaction's pointers or layers do not fit the contract: its source hash is another contract's" {
		t.Fatalf("call under a grant for other code = %v", ev)
	}

	// The same app in another browser: a new key, which Alice connects with
	// one signature; the app's permissions apply to it, nothing to choose again.
	app2, _ := identity.NewP256Key()
	write2 := func(value int) any {
		return call(t, a.URL, "POST", alice.id, "contract_write", cid, "setValue",
			alice.queryWith(t, identity.P256Signer{Key: app2}, "contract_write", alice.id, cid,
				map[string]any{"method": "setValue", "values": map[string]any{"value": value}}))
	}
	refused("a browser alice did not connect", write2(9), "nor an app it connected")
	device, _ := identity.SignDevice(identity.Device{Agent: alice.addr, App: "https://app.example",
		AppKey: identity.PublicKey(app2), Nonce: identity.NewNonce()}, alice.root)
	if got := call(t, a.URL, "PUT", alice.id, "register_app", "", "", map[string]any{"device": device}); got != true {
		t.Fatalf("connect a device = %v", got)
	}
	id, ok = write2(9).(string)
	if !ok {
		t.Fatalf("silent write from the second browser = %v", id)
	}
	if ev := ea.waitFor(t, id); ev["reply"] != "2" {
		t.Fatalf("silent write from the second browser = %v", ev)
	}
	otherSite, _ := identity.SignDevice(identity.Device{Agent: alice.addr, App: "https://unknown.example",
		AppKey: identity.PublicKey(app2), Nonce: "n"}, alice.root)
	refused("one browser key for two sites", call(t, a.URL, "PUT", alice.id, "register_app", "", "",
		map[string]any{"device": otherSite}), "belongs to")

	// Connecting a new app: it learns who alice is, and may do nothing without asking.
	app3, _ := identity.NewP256Key()
	connect, _ := identity.SignDevice(identity.Device{Agent: alice.addr, App: "https://new.example",
		AppKey: identity.PublicKey(app3), Nonce: identity.NewNonce()}, alice.root)
	if got := call(t, a.URL, "PUT", alice.id, "register_app", "", "", map[string]any{"device": connect}); got != true {
		t.Fatalf("connect a new app = %v", got)
	}
	refused("a connected app's read", call(t, a.URL, "POST", alice.id, "contract_read", cid, "getValue",
		alice.queryWith(t, identity.P256Signer{Key: app3}, "contract_read", alice.id, cid,
			map[string]any{"method": "getValue", "values": map[string]any{"who": alice.id}})), "needs your approval")
	listAuth, _ := json.Marshal(alice.queryWith(t, identity.P256Signer{Key: app3}, "get_contracts", alice.id, "", nil))
	if got := getAuth(t, a.URL, alice.id, "get_contracts", "", string(listAuth)); fmt.Sprint(got) != "[]" {
		t.Fatalf("a connected app's contracts = %v", got)
	}
	if got := call(t, a.URL, "PUT", alice.id, "revoke_app", "", "", alice.queryWith(t, alice.root, "revoke_app",
		alice.id, "", map[string]any{"app": "https://new.example"})); got != true {
		t.Fatalf("revoke the new app = %v", got)
	}

	// Alice sees her apps, and disconnects one, with all its browsers, with her root key.
	apps := getAuth(t, a.URL, alice.id, "get_apps", "", alice.auth(t, "get_apps", alice.id, "", nil)).([]any)
	if len(apps) != 1 || apps[0].(map[string]any)["app"] != "https://app.example" || len(apps[0].(map[string]any)["keys"].([]any)) != 2 {
		t.Fatalf("get_apps = %v", apps)
	}
	revoke := alice.queryWith(t, alice.root, "revoke_app", alice.id, "", map[string]any{"app": "https://app.example"})
	if got := call(t, a.URL, "PUT", alice.id, "revoke_app", "", "", revoke); got != true {
		t.Fatalf("revoke = %v", got)
	}
	refused("the second browser of a revoked app", write2(10), "nor an app it connected")
	refused("a revoked app", write(8), "nor an app it connected")

	// A grant must name this node; the root key alone registers.
	other, _ := identity.NewP256Key()
	consent, grants, _ := identity.SignPermission(identity.Consent{Agent: alice.addr, App: "https://x", AppKey: identity.PublicKey(other),
		SourceHash: codeHash, Functions: []string{"setValue(uint256)"}, Nonce: "n"}, ethcommon.HexToAddress(b.NodeKey()), alice.root)
	refused("a grant for another node", call(t, a.URL, "PUT", alice.id, "register_app", "", "",
		map[string]any{"consent": consent, "grants": grants}), "another agent, node or source")
	byApp, _ := identity.SignConsent(consent.Consent, identity.P256Signer{Key: other})
	refused("a consent the app signed itself", call(t, a.URL, "PUT", alice.id, "register_app", "", "",
		map[string]any{"consent": byApp}), "signature")

	// agent_info finds the agent from its root passkey, for a new device.
	resp, err := http.Get(a.URL + "/ibc/app?action=agent_info&credential=" + hexutil.Encode(alice.credential))
	if err != nil {
		t.Fatal(err)
	}
	var found map[string]any
	_ = json.NewDecoder(resp.Body).Decode(&found)
	resp.Body.Close()
	if found["agent"] != alice.id || found["rootScheme"] != "webauthn" {
		t.Fatalf("agent_info by credential = %v", found)
	}
}

// A contract's approve_partner refuses an agent it did not invite.
func TestJoinRefusedByContractPolicy(t *testing.T) {
	a, b := startNode(t, Config{}), startNode(t, Config{})
	owner, stranger := newUser(t), newUser(t)
	ea, eb := openStream(t, a.URL, owner, ""), openStream(t, b.URL, stranger, "")
	owner.register(t, a, ea)
	stranger.register(t, b, eb)
	cid := owner.deploy(t, a, ea, "Club", "", nil)
	stranger.join(t, b, a, owner, cid, "Club")
	if ev := eb.waitAction(t, "join_contract"); ev["reply"] != false {
		t.Fatalf("join event = %v", ev)
	}
	if got := stranger.get(t, b, "get_contract", cid); fmt.Sprint(got) != "map[]" {
		t.Fatalf("the refused agent has the contract: %v", got)
	}
}

func TestImmediateProtocol(t *testing.T) {
	a := startNode(t, Config{})
	alice := newUser(t)
	events := openStream(t, a.URL, alice, "")
	alice.register(t, a, events)
	cid := alice.deploy(t, a, events, "Registry", "immediate", map[string]any{"initialName": "solo", "start": 0})
	if ev := alice.write(t, a, events, cid, "setValue", map[string]any{"value": 5}); ev["reply"] != "1" {
		t.Fatalf("write = %v", ev)
	}
}

func TestStreamScopes(t *testing.T) {
	a := startNode(t, Config{})
	alice := newUser(t)
	setup := openStream(t, a.URL, alice, "")
	alice.register(t, a, setup)
	c1 := alice.deploy(t, a, setup, "Registry", "", map[string]any{"initialName": "one", "start": 0})
	c2 := alice.deploy(t, a, setup, "Registry", "", map[string]any{"initialName": "two", "start": 0})

	all := openStream(t, a.URL, alice, "")
	only1 := openStream(t, a.URL, alice, c1)
	other := openStream(t, a.URL, newUser(t), "")
	w2 := alice.write(t, a, setup, c2, "setValue", map[string]any{"value": 1})["request"]
	w1 := alice.write(t, a, setup, c1, "setValue", map[string]any{"value": 1})["request"]
	seen := map[any]bool{}
	for len(seen) < 2 {
		seen[all.waitAction(t, "contract_write")["request"]] = true
	}
	if !seen[w1] || !seen[w2] {
		t.Fatalf("all-contracts stream saw %v", seen)
	}
	if ev := only1.waitAction(t, "contract_write"); ev["request"] != w1 {
		t.Fatalf("contract-scoped stream got %v, want only %v", ev, w1)
	}
	select {
	case ev := <-other.events:
		t.Fatalf("another agent's stream got %v", ev)
	case <-time.After(100 * time.Millisecond):
	}
}

func TestDataSurvivesRestart(t *testing.T) {
	dir := t.TempDir()
	a := startNode(t, Config{DataDir: dir})
	alice := newUser(t)
	events := openStream(t, a.URL, alice, "")
	alice.register(t, a, events)
	cid := alice.deploy(t, a, events, "Registry", "", map[string]any{"initialName": "kept", "start": 0})
	alice.write(t, a, events, cid, "setValue", map[string]any{"value": 5})
	nodeKey := a.NodeKey()
	// node_info reports the size of the data folder.
	info := call(t, a.URL, "GET", "", "node_info", "", "", nil).(map[string]any)
	if size, err := info["storage"].(json.Number).Int64(); err != nil || size <= 0 {
		t.Fatalf("node_info storage = %v", info["storage"])
	}
	if err := a.Close(); err != nil {
		t.Fatal(err)
	}

	b := startNode(t, Config{DataDir: dir})
	if b.NodeKey() != nodeKey {
		t.Fatalf("node key changed across a restart: %s, %s", nodeKey, b.NodeKey())
	}
	if got := alice.read(t, b, cid, "counter", nil); got != "1" {
		t.Fatalf("counter after restart = %v", got)
	}
	// Consensus resumes: a new write is ordered and applied.
	events = openStream(t, b.URL, alice, "")
	if ev := alice.write(t, b, events, cid, "setValue", map[string]any{"value": 6}); ev["reply"] != "2" {
		t.Fatalf("write after restart = %v", ev)
	}
}

func TestServeShutsDownWithOpenStreams(t *testing.T) {
	n, err := New(Config{DataDir: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	served := make(chan error, 1)
	go func() { served <- n.Serve(ctx, ln) }()
	base := "http://" + ln.Addr().String()
	s := openStream(t, base, newUser(t), "")

	cancel()
	select {
	case err := <-served:
		if err != nil {
			t.Fatalf("Serve: %v", err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("Serve did not return with an open event stream")
	}
	for range s.events { // the stream ends
	}
}

// The node serves its web interface next to the API.
func TestWebInterface(t *testing.T) {
	a := startNode(t, Config{})
	for path, want := range map[string]string{
		"/":                               "text/html",
		"/contract.html":                  "text/html",
		"/js/index.js":                    "text/javascript",
		"/js/vendor/noble-hashes/sha3.js": "text/javascript",
		"/js/vendor/noble-hashes/_u64.js": "text/javascript",
		"/app.mjs":                        "text/javascript",
		"/style.css":                      "text/css",
	} {
		resp, err := http.Get(a.URL + path)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		if resp.StatusCode != http.StatusOK || !strings.HasPrefix(resp.Header.Get("Content-Type"), want) {
			t.Errorf("GET %s: %s, %q", path, resp.Status, resp.Header.Get("Content-Type"))
		}
	}
	resp, err := http.Post(a.URL+"/", "text/plain", nil)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusMethodNotAllowed {
		t.Errorf("POST /: %s", resp.Status)
	}
	// The API is still reached under /ibc/app.
	// A node without a data folder (in memory) reports no storage.
	if info := call(t, a.URL, "GET", "", "node_info", "", "", nil).(map[string]any); info["nodeKey"] != a.NodeKey() || info["storage"] != nil {
		t.Errorf("node_info = %v", info)
	}
}

// An app the user trusts with a source: the user's node joins contracts of
// it silently, under the user's grant for joins, and makes the user's copy
// public when the app asks and the consent lets it. The members check the
// grant, and refuse a join of another source. The app then makes the copy
// private again, and leaves, under the grant for leaves.
func TestSilentJoin(t *testing.T) {
	a, b := startNode(t, Config{}), startNode(t, Config{})
	alice, bob := newUser(t), newUser(t)
	ea, eb := openStream(t, a.URL, alice, ""), openStream(t, b.URL, bob, "")
	alice.register(t, a, ea)
	bob.register(t, b, eb)
	cid := alice.deploy(t, a, ea, "Registry", "", map[string]any{"initialName": "silent", "start": 0})
	codeHash := identity.SourceHash(readSource(t, "Registry"))
	app, _ := identity.NewP256Key()
	join := func(source ethcommon.Hash, public bool) any {
		q := bob.queryWith(t, identity.P256Signer{Key: app}, "join_contract", bob.id, cid, map[string]any{
			"sourceHash": source.Hex(), "partner": map[string]any{"address": a.URL, "agent": alice.id}, "public": public})
		return call(t, b.URL, "PUT", bob.id, "join_contract", cid, "", q)
	}
	setPublic := func(public bool) any {
		q := bob.queryWith(t, identity.P256Signer{Key: app}, "set_public", bob.id, cid, map[string]any{"public": public})
		return call(t, b.URL, "PUT", bob.id, "set_public", cid, "", q)
	}
	leave := func() any {
		q := bob.queryWith(t, identity.P256Signer{Key: app}, "leave_contract", bob.id, cid, map[string]any{})
		return call(t, b.URL, "PUT", bob.id, "leave_contract", cid, "", q)
	}
	refused := func(what string, got any, want string) {
		t.Helper()
		if !strings.Contains(fmt.Sprint(got), want) {
			t.Fatalf("%s: got %v, want an error with %q", what, got, want)
		}
	}
	consent := func(source ethcommon.Hash, joins, public bool) identity.Consent {
		return identity.Consent{Agent: bob.addr, App: "https://app.example", AppKey: identity.PublicKey(app),
			SourceHash: source, Read: true, Join: joins, Public: public, Nonce: identity.NewNonce()}
	}
	isPublic := func() any {
		summary, _ := bob.get(t, b, "get_contract", cid).(map[string]any)
		return summary["public"]
	}

	refused("an app bob did not connect", join(codeHash, false), "nor an app it connected")
	if got := bob.permit(t, b, consent(codeHash, false, false)); got != true {
		t.Fatalf("permit = %v", got)
	}
	refused("joins not allowed", join(codeHash, false), "needs your approval")

	// Trusted with another source: the node signs, and the members refuse it.
	other := identity.SourceHash(identity.Sources{"Other.sol": "another source"})
	if got := bob.permit(t, b, consent(other, true, false)); got != true {
		t.Fatalf("permit another source = %v", got)
	}
	if _, ok := join(other, false).(string); !ok {
		t.Fatal("the node did not send the join of another source")
	}
	if ev := eb.waitAction(t, "join_contract"); ev["reply"] != false {
		t.Fatalf("join of another source = %v", ev)
	}

	if got := bob.permit(t, b, consent(codeHash, true, false)); got != true {
		t.Fatalf("permit joins = %v", got)
	}
	refused("a public copy, not allowed", join(codeHash, true), "making your copy public needs your approval")
	if got := bob.permit(t, b, consent(codeHash, true, true)); got != true {
		t.Fatalf("permit joins and public = %v", got)
	}
	if _, ok := join(codeHash, true).(string); !ok {
		t.Fatal("the node did not send the join")
	}
	if ev := eb.waitAction(t, "join_contract"); ev["reply"] != true {
		t.Fatalf("silent join = %v", ev)
	}
	if got := isPublic(); got != true {
		t.Fatalf("bob's copy is not public: %v", got)
	}

	// Private again, and public again: the consent's public lets the app.
	if got := setPublic(false); got != false || isPublic() != false {
		t.Fatalf("set_public false = %v, public %v", got, isPublic())
	}
	if got := setPublic(true); got != true || isPublic() != true {
		t.Fatalf("set_public true = %v, public %v", got, isPublic())
	}

	// Leaving needs the grant for leaves.
	refused("leaves not allowed", leave(), "leaving this contract needs your approval")
	c := consent(codeHash, true, false)
	c.Leave = true
	if got := bob.permit(t, b, c); got != true {
		t.Fatalf("permit leaves = %v", got)
	}
	refused("set_public not allowed", setPublic(false), "making your copy private needs your approval")
	// A leave signed under a grant for other code: the members refuse it.
	wrong, _ := identity.CertifyGrant(identity.Grant{Agent: bob.addr, NodeKey: identity.Address(b.nodeKey),
		SourceHash: other, Kind: identity.KindLeave, Nonce: "n"}, bob.root)
	stx, _ := identity.SignTx(identity.Transaction{Contract: cid, Kind: identity.KindLeave, Agent: bob.addr, Nonce: "w",
		Body: `{"member":"` + bob.id + `"}`, SourceHash: other}, identity.Secp256k1Signer{Key: b.nodeKey, Cert: wrong})
	wid := call(t, b.URL, "PUT", bob.id, "leave_contract", cid, "", stx)
	if ev := eb.waitFor(t, fmt.Sprint(wid)); ev["reply"] != false {
		t.Fatalf("leave under a grant for other code = %v", ev)
	}
	id, ok := leave().(string)
	if !ok {
		t.Fatal("the node did not send the leave")
	}
	if ev := eb.waitFor(t, id); ev["reply"] != true {
		t.Fatalf("silent leave = %v", ev)
	}
}

// An app the user trusts with a source deploys it silently: the user's node
// compiles it, signs the deploy under the user's grant for deploys, and makes
// the copy public, as the app asks and the consent lets it. It needs a Solidity compiler: set
// IBC_SOLC (as for package compiler's tests).
func TestSilentDeploy(t *testing.T) {
	solc := os.Getenv("IBC_SOLC")
	if solc == "" {
		t.Skip("no Solidity compiler: set IBC_SOLC")
	}
	a := startNode(t, Config{Solc: strings.Fields(solc)})
	alice := newUser(t)
	ea := openStream(t, a.URL, alice, "")
	alice.register(t, a, ea)
	source := readSource(t, "Registry")
	app, _ := identity.NewP256Key()
	deploy := func() any {
		q := alice.queryWith(t, identity.P256Signer{Key: app}, "deploy_contract", alice.id, "", map[string]any{
			"source": source, "name": "silent", "constructor": map[string]any{"initialName": "silent", "start": 3},
			"public": true})
		return call(t, a.URL, "PUT", alice.id, "deploy_contract", "", "", q)
	}
	c := identity.Consent{Agent: alice.addr, App: "https://app.example", AppKey: identity.PublicKey(app),
		SourceHash: identity.SourceHash(source), Read: true, Nonce: identity.NewNonce()}
	if got := alice.permit(t, a, c); got != true {
		t.Fatalf("permit = %v", got)
	}
	if got := deploy(); !strings.Contains(fmt.Sprint(got), "needs your approval") {
		t.Fatalf("deploy without the permission: %v", got)
	}
	c.Deploy, c.Public, c.Nonce = true, true, identity.NewNonce()
	if got := alice.permit(t, a, c); got != true {
		t.Fatalf("permit deploys = %v", got)
	}
	cid, ok := deploy().(string)
	if !ok {
		t.Fatal("the node did not deploy")
	}
	if ev := ea.waitFor(t, cid); ev["reply"] != true {
		t.Fatalf("silent deploy = %v", ev)
	}
	if info := alice.read(t, a, cid, "info", nil).([]any); info[0] != "silent" || info[1] != "3" {
		t.Fatalf("info = %v: the constructor's arguments", info)
	}
	deadline := time.Now().Add(5 * time.Second)
	for {
		summary, _ := alice.get(t, a, "get_contract", cid).(map[string]any)
		if summary["public"] == true {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("the deployed copy is not public")
		}
		time.Sleep(20 * time.Millisecond)
	}
}
