// Package examples_test runs the calls shown in docs/usage.md against the
// example contracts, so the documented results stay true.
package examples_test

import (
	"bufio"
	"bytes"
	"context"
	"crypto/ecdsa"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	ethcommon "github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/core/rawdb"
	"github.com/ethereum/go-ethereum/crypto"

	"github.com/ouripoupko/ibc-go/compiler"
	"github.com/ouripoupko/ibc-go/identity"
	"github.com/ouripoupko/ibc-go/node"
)

// client talks to a node as the user, signing with the user's root key (the
// passkey's role in a browser).
type client struct {
	t       *testing.T
	url     string
	nodeKey string
	key     *ecdsa.PrivateKey  // the root key
	writer  identity.KeySigner // the root key, as a signer
	agent   string             // the root key's address
	events  chan map[string]any
	hang    *atomic.Bool // while set, the node accepts requests but never answers
	offline *atomic.Bool // while set, the node refuses other nodes' messages (it is down for them)
	gone    *atomic.Bool // set when the node moved: its old URL answers nothing but errors
	handler http.Handler // the node's, to serve it at another URL
}

func newClient(t *testing.T) *client {
	t.Helper()
	// No compiler in the tests: a joined contract's source counts as checked.
	n, err := node.New(node.Config{DB: rawdb.NewMemoryDatabase(),
		CheckSource: func(context.Context, identity.Sources, json.RawMessage, compiler.Claim) (string, string) {
			return compiler.Verified, ""
		}})
	if err != nil {
		t.Fatal(err)
	}
	hang, gone, offline, release := new(atomic.Bool), new(atomic.Bool), new(atomic.Bool), make(chan struct{})
	handler := n.Handler()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if hang.Load() {
			<-release // like a suspended phone: the connection is open, no answer comes
			return
		}
		if gone.Load() {
			http.Error(w, "moved", http.StatusServiceUnavailable)
			return
		}
		if offline.Load() && r.URL.Query().Get("action") == "a2a_consent" {
			http.Error(w, "down", http.StatusServiceUnavailable)
			return
		}
		handler.ServeHTTP(w, r)
	}))
	t.Cleanup(srv.Close)
	t.Cleanup(func() { _ = n.Close() })
	t.Cleanup(func() { close(release) })
	key, err := crypto.GenerateKey()
	if err != nil {
		t.Fatal(err)
	}
	c := &client{t: t, url: srv.URL, nodeKey: n.NodeKey(), key: key, writer: identity.Secp256k1Signer{Key: key}, agent: identity.Address(key).Hex(),
		events: make(chan map[string]any, 100), hang: hang, gone: gone, offline: offline, handler: handler}
	c.openStream()
	return c
}

// sign signs a transaction of the user, with the pointers and the source
// hash its node gives (get_frontier), as the node's page does.
func (c *client) sign(kind, contract string, body any) identity.SignedTx {
	c.t.Helper()
	raw, _ := json.Marshal(body)
	f := c.frontier(contract)
	stx, err := identity.SignTx(identity.Transaction{Contract: contract, Kind: kind, Agent: identity.Address(c.key),
		Nonce: identity.NewNonce(), Body: string(raw), AgentPointers: f.AgentPointers,
		ContractPointers: f.ContractPointers, SourceHash: f.SourceHash}, c.writer)
	if err != nil {
		c.t.Fatal(err)
	}
	return stx
}

// query signs a query of the user for its own agent's copy.
func (c *client) query(key identity.KeySigner, agent ethcommon.Address, action, contract string, body any) identity.SignedQuery {
	c.t.Helper()
	raw := ""
	if body != nil {
		b, _ := json.Marshal(body)
		raw = string(b)
	}
	sq, err := identity.SignQuery(identity.Query{Agent: agent, Action: action, Target: c.agent,
		Contract: contract, Body: raw, Time: uint64(time.Now().Unix()), Nonce: identity.NewNonce()}, key)
	if err != nil {
		c.t.Fatal(err)
	}
	return sq
}

func (c *client) openStream() {
	auth, _ := json.Marshal(c.query(c.writer, identity.Address(c.key), "stream", "", nil))
	resp, err := http.Get(c.url + "/stream?" + url.Values{"auth": {string(auth)}}.Encode())
	if err != nil {
		c.t.Fatal(err)
	}
	c.t.Cleanup(func() { resp.Body.Close() })
	connected := make(chan struct{})
	go func() {
		sc := bufio.NewScanner(resp.Body)
		sc.Buffer(nil, 1<<20)
		first := true
		for sc.Scan() {
			data, ok := strings.CutPrefix(sc.Text(), "data: ")
			if !ok {
				continue
			}
			if first {
				close(connected)
				first = false
			}
			if data != "" {
				var ev map[string]any
				dec := json.NewDecoder(strings.NewReader(data))
				dec.UseNumber()
				if dec.Decode(&ev) == nil {
					c.events <- ev
				}
			}
		}
	}()
	<-connected
}

func (c *client) request(verb, action, contract, method string, body any) any {
	c.t.Helper()
	path := c.agent
	if contract != "" {
		path += "/" + contract
	}
	if method != "" {
		path += "/" + method
	}
	raw, _ := json.Marshal(body)
	req, _ := http.NewRequest(verb, c.url+"/ibc/app/"+path+"?action="+action, bytes.NewReader(raw))
	req.Header.Set("Content-Type", "application/json")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		c.t.Fatal(err)
	}
	defer resp.Body.Close()
	data, _ := io.ReadAll(resp.Body)
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.UseNumber()
	var out any
	if err := dec.Decode(&out); err != nil {
		c.t.Fatalf("%s: %v (%s)", action, err, data)
	}
	return out
}

func (c *client) await(request any) map[string]any {
	c.t.Helper()
	timeout := time.After(10 * time.Second)
	for {
		select {
		case ev := <-c.events:
			if ev["request"] == request {
				return ev
			}
		case <-timeout:
			c.t.Fatalf("no event for %v", request)
		}
	}
}

func (c *client) register() {
	sr, err := identity.SignRegistration(identity.Registration{Agent: identity.Address(c.key), Node: c.url,
		NodeKey: ethcommon.HexToAddress(c.nodeKey), Nonce: identity.NewNonce()}, identity.Secp256k1Signer{Key: c.key})
	if err != nil {
		c.t.Fatal(err)
	}
	c.await(c.request("PUT", "register_agent", "", "", sr))
}

// deploy returns the contract id and the reply of the deploy event.
func (c *client) deploy(name string, ctor map[string]any) (string, any) {
	c.t.Helper()
	bin, err := os.ReadFile("build/" + name + ".bin")
	if err != nil {
		c.t.Fatal(err)
	}
	abiJSON, err := os.ReadFile("build/" + name + ".abi")
	if err != nil {
		c.t.Fatal(err)
	}
	var items []map[string]any
	if err := json.Unmarshal(abiJSON, &items); err != nil {
		c.t.Fatal(err)
	}
	// The constructor's arguments, encoded by the node; and the membership
	// functions the contract defines.
	args, membership := "0x", []string{}
	for _, item := range items {
		if item["type"] == "constructor" {
			enc, ok := c.request("POST", "encode", "", "", map[string]any{"abi": item, "values": ctor}).(map[string]any)
			if !ok || enc["data"] == nil {
				c.t.Fatalf("encode the constructor: %v", enc)
			}
			args = enc["data"].(string)
		}
		for _, f := range identity.MembershipFunctions {
			if item["type"] == "function" && item["name"] == f {
				membership = append(membership, f)
			}
		}
	}
	ev := c.await(c.request("PUT", "deploy_contract", "", "", c.sign(identity.KindDeploy, "", map[string]any{
		"name": name, "contract": name + ".sol:" + name, "default_app": "", "profile": "",
		"code": strings.TrimSpace(string(bin)), "args": args,
		"abis": map[string]json.RawMessage{name + ".sol:" + name: abiJSON}, "membership": membership,
		"node": c.url, "nodeKey": c.nodeKey, "source": source(c.t, name),
		"compiler": map[string]any{"version": "0.8.38+commit.1835d247.Emscripten.clang", "settings": compiler.Settings},
	})))
	return ev["contract"].(string), ev["reply"]
}

// encode returns the calldata of a call of method, as a client makes it: the
// function from the contract's ABIs, encoded by the node. If the node cannot
// encode it, encode returns its message instead.
func (c *client) encode(contract, method string, values map[string]any) (string, any) {
	c.t.Helper()
	abis, _ := c.getContract(contract)["abis"].(map[string]any)
	var item any
	for _, a := range abis {
		for _, x := range a.([]any) {
			if f := x.(map[string]any); f["type"] == "function" && f["name"] == method {
				item = f
			}
		}
	}
	if item == nil {
		return "", map[string]any{"message": fmt.Sprintf("unknown method %q", method)}
	}
	if values == nil {
		values = map[string]any{}
	}
	enc, _ := c.request("POST", "encode", "", "", map[string]any{"abi": item, "values": values}).(map[string]any)
	if data, ok := enc["data"].(string); ok {
		return data, nil
	}
	return "", enc
}

// write sends a transaction calling method, signed by the root, and returns
// its outcome's reply; or the node's message if it cannot encode the call.
func (c *client) write(contract, method string, values map[string]any) any {
	c.t.Helper()
	data, refused := c.encode(contract, method, values)
	if refused != nil {
		return refused
	}
	stx := c.sign(identity.KindCall, contract, map[string]any{"data": data})
	return c.await(c.request("POST", "contract_write", contract, method, stx))["reply"]
}

// connectApp records the user's consent for an app's key, for contracts of
// codeHash: reads without asking if read, and the functions the node may sign
// silently (with the grant for this node, signed by the root).
func (c *client) connectApp(appKey *ecdsa.PrivateKey, codeHash ethcommon.Hash, read bool, functions ...string) any {
	c.t.Helper()
	agent := identity.Address(c.key)
	consent, grants, err := identity.SignPermission(identity.Consent{Agent: agent, App: "https://app.example",
		AppKey: identity.PublicKey(appKey), SourceHash: codeHash, Read: read, Functions: functions, Nonce: identity.NewNonce()},
		ethcommon.HexToAddress(c.nodeKey), c.writer)
	if err != nil {
		c.t.Fatal(err)
	}
	return c.request("PUT", "register_app", "", "", map[string]any{"consent": consent, "grants": grants})
}

// appWrite asks the node, as the app, to call method silently; the node signs
// it if the user allowed it.
func (c *client) appWrite(appKey *ecdsa.PrivateKey, contract, method string, values map[string]any) any {
	c.t.Helper()
	reply := c.request("POST", "contract_write", contract, method,
		c.query(identity.P256Signer{Key: appKey}, identity.Address(c.key), "contract_write", contract,
			map[string]any{"method": method, "values": values}))
	if _, isID := reply.(string); !isID {
		return reply // refused: {"message": ...}
	}
	return c.await(reply)["reply"]
}

// appRead reads as the app.
func (c *client) appRead(appKey *ecdsa.PrivateKey, contract, method string, values map[string]any) any {
	c.t.Helper()
	return c.readAs(identity.P256Signer{Key: appKey}, identity.Address(c.key), contract, method, values)
}

func (c *client) read(contract, method string, values map[string]any) any {
	c.t.Helper()
	return c.readAs(c.writer, identity.Address(c.key), contract, method, values)
}

// readAs reads the user's copy of a contract, signed by key.
func (c *client) readAs(key identity.KeySigner, agent ethcommon.Address, contract, method string, values map[string]any) any {
	c.t.Helper()
	if values == nil {
		values = map[string]any{}
	}
	return c.request("POST", "contract_read", contract, method,
		c.query(key, agent, "contract_read", contract, map[string]any{"method": method, "values": values}))
}

// expect compares a reply to the JSON shown in the docs.
func expect(t *testing.T, what string, got any, wantJSON string) {
	t.Helper()
	gotJSON, _ := json.Marshal(got)
	if string(gotJSON) != wantJSON {
		t.Errorf("%s = %s, want %s", what, gotJSON, wantJSON)
	}
}

func TestCounter(t *testing.T) {
	c := newClient(t)
	c.register()
	counter, reply := c.deploy("Counter", map[string]any{"start": 10})
	expect(t, "deploy", reply, `true`)

	expect(t, "increment(5)", c.write(counter, "increment", map[string]any{"amount": 5}), `"15"`)
	expect(t, "increment(0)", c.write(counter, "increment", map[string]any{"amount": 0}),
		`"execution reverted: amount must be positive"`)
	expect(t, "count", c.read(counter, "count", nil), `"15"`)
	expect(t, "myContribution", c.read(counter, "myContribution", nil), `"5"`)
	expect(t, "owner", c.read(counter, "owner", nil), fmt.Sprintf("%q", c.agent))
	// The getter of a public mapping has an unnamed parameter: key "0".
	expect(t, "contributions", c.read(counter, "contributions", map[string]any{"0": c.agent}), `"5"`)
	// A read-only call of a write method changes nothing.
	// A read runs only view and pure functions.
	expect(t, "read increment", c.read(counter, "increment", map[string]any{"amount": 100}),
		`{"message":"increment changes state: send it as a transaction (contract_write)"}`)
	expect(t, "count after read", c.read(counter, "count", nil), `"15"`)
	expect(t, "reset", c.write(counter, "reset", nil), `null`)
	expect(t, "count after reset", c.read(counter, "count", nil), `"0"`)
	expect(t, "missing argument", c.write(counter, "increment", nil), `{"message":"increment: missing argument \"amount\""}`)
	// An event says when a call failed: a function may return a string too.
	stx := c.sign(identity.KindCall, counter, map[string]any{"data": "0x12345678"})
	if ev := c.await(c.request("POST", "contract_write", counter, "", stx)); ev["error"] != "execution reverted" {
		t.Errorf("event of calldata no function answers = %v", ev)
	}
	data, _ := c.encode(counter, "increment", map[string]any{"amount": 1})
	stx = c.sign(identity.KindCall, counter, map[string]any{"data": data})
	if ev := c.await(c.request("POST", "contract_write", counter, "", stx)); ev["error"] != nil {
		t.Errorf("event of a call that worked = %v", ev)
	}
	expect(t, "no such contract", c.read("nope", "count", nil), `{"message":"no such contract"}`)
}

func TestPoll(t *testing.T) {
	c := newClient(t)
	c.register()
	_, reply := c.deploy("Poll", map[string]any{"text": "Lunch?", "choices": []string{"only one"}})
	expect(t, "deploy with one option", reply, `"execution reverted: a poll needs at least two options"`)

	poll, reply := c.deploy("Poll", map[string]any{"text": "Lunch?", "choices": []string{"pizza", "salad", "soup"}})
	expect(t, "deploy", reply, `true`)
	expect(t, "vote(1)", c.write(poll, "vote", map[string]any{"option": 1}), `"1"`)
	expect(t, "vote again", c.write(poll, "vote", map[string]any{"option": 2}), `"execution reverted: AlreadyVoted(1)"`)
	expect(t, "vote(7)", c.write(poll, "vote", map[string]any{"option": 7}), `"execution reverted: NoSuchOption(7, 3)"`)
	expect(t, "results", c.read(poll, "results", nil), `["Lunch?",["pizza","salad","soup"],["0","1","0"]]`)
	expect(t, "myVote", c.read(poll, "myVote", nil), `[true,"1"]`)
	expect(t, "voters", c.read(poll, "voters", nil), `"1"`)
}

func TestBoard(t *testing.T) {
	c := newClient(t)
	c.register()
	board, reply := c.deploy("Board", nil)
	expect(t, "deploy", reply, `true`)
	alice := c.agent

	expect(t, "post", c.write(board, "post", map[string]any{"text": "hello ibc"}), `"0"`)
	expect(t, "post", c.write(board, "post", map[string]any{"text": "second post"}), `"1"`)
	expect(t, "empty post", c.write(board, "post", map[string]any{"text": ""}), `"execution reverted: empty post"`)

	post, ok := c.read(board, "getPost", map[string]any{"id": 0}).(map[string]any)
	if !ok || post["author"] != alice || post["text"] != "hello ibc" || post["time"] == nil {
		t.Errorf("getPost(0) = %v", post)
	}
	latest, ok := c.read(board, "latest", map[string]any{"limit": 5}).([]any)
	if !ok || len(latest) != 2 || latest[0].(map[string]any)["text"] != "second post" {
		t.Errorf("latest(5) = %v", latest)
	}
	expect(t, "myPosts", c.read(board, "myPosts", nil), `["0","1"]`)
	expect(t, "count", c.read(board, "count", nil), `"2"`)
	expect(t, "whoAmI", c.read(board, "whoAmI", nil), fmt.Sprintf("%q", alice))
	expect(t, "getPost(9)", c.read(board, "getPost", map[string]any{"id": 9}), `{"error":"execution reverted: no such post"}`)
}

// Chat, used by an app: the user lets the app post and like silently (the
// node signs, under the user's grant); the topic needs the user's root key.
func TestChat(t *testing.T) {
	c := newClient(t)
	c.register()
	chat, reply := c.deploy("Chat", map[string]any{"initialTopic": "lunch"})
	expect(t, "deploy", reply, `true`)
	chatCode := identity.SourceHash(source(t, "Chat"))
	app, _ := identity.NewP256Key()

	// Before the user connects the app, it can do nothing.
	if got := c.appRead(app, chat, "topic", nil); !strings.Contains(fmt.Sprint(got), "not agent") {
		t.Errorf("read by an unknown app: %v", got)
	}
	expect(t, "connect the app", c.connectApp(app, chatCode, true, "post(string)", "like(uint256)"), `true`)

	expect(t, "silent post", c.appWrite(app, chat, "post", map[string]any{"text": "hi"}), `"0"`)
	expect(t, "silent like", c.appWrite(app, chat, "like", map[string]any{"id": 0}), `"1"`)
	expect(t, "silent read", c.appRead(app, chat, "topic", nil), `"lunch"`)
	expect(t, "silent setTopic", c.appWrite(app, chat, "setTopic", map[string]any{"newTopic": "dinner"}),
		`{"message":"calling setTopic(string) needs your approval on your node's page"}`)
	expect(t, "setTopic signed by the root", c.write(chat, "setTopic", map[string]any{"newTopic": "dinner"}), `null`)
	expect(t, "topic", c.read(chat, "topic", nil), `"dinner"`)

	// The app's permissions are for Chat's code: other contracts need approval.
	counter, _ := c.deploy("Counter", map[string]any{"start": 1})
	expect(t, "app writes to Counter", c.appWrite(app, counter, "increment", map[string]any{"amount": 1}),
		`{"message":"calling increment(uint256) needs your approval on your node's page"}`)
	expect(t, "app reads Counter", c.appRead(app, counter, "count", nil),
		`{"message":"reading this contract needs your approval on your node's page"}`)

	// Without silent reads, reading asks too.
	expect(t, "reads off", c.connectApp(app, chatCode, false, "post(string)"), `true`)
	expect(t, "read with reads off", c.appRead(app, chat, "topic", nil),
		`{"message":"reading this contract needs your approval on your node's page"}`)
	expect(t, "post still silent", c.appWrite(app, chat, "post", map[string]any{"text": "again"}), `"1"`)

	// A grant for a function the consent does not name: refused; and a
	// missing grant: refused.
	bad, _ := identity.NewP256Key()
	agent := identity.Address(c.key)
	consent, grants, _ := identity.SignPermission(identity.Consent{Agent: agent, App: "https://app.example", AppKey: identity.PublicKey(bad),
		SourceHash: chatCode, Read: true, Functions: []string{"post(string)"}, Nonce: "n"}, ethcommon.HexToAddress(c.nodeKey), c.writer)
	extra, _ := identity.CertifyGrant(identity.Grant{Agent: agent, NodeKey: ethcommon.HexToAddress(c.nodeKey),
		SourceHash: chatCode, Kind: identity.KindCall, Function: "setTopic(string)", Nonce: "n"}, c.writer)
	got := c.request("PUT", "register_app", "", "", map[string]any{"consent": consent, "grants": append(grants, extra)})
	if !strings.Contains(fmt.Sprint(got), "does not ask for") {
		t.Errorf("an extra grant: %v", got)
	}
	got = c.request("PUT", "register_app", "", "", map[string]any{"consent": consent})
	if !strings.Contains(fmt.Sprint(got), "needs a grant") {
		t.Errorf("a missing grant: %v", got)
	}
}

// getContract returns the user's summary of a contract.
// frontierReply is the node's reply to get_frontier.
type frontierReply struct {
	AgentPointers    []ethcommon.Hash `json:"agentPointers"`
	ContractPointers []ethcommon.Hash `json:"contractPointers"`
	SourceHash       ethcommon.Hash   `json:"sourceHash"`
}

// frontier asks the user's node what goes in its next transaction in contract.
func (c *client) frontier(contract string) frontierReply {
	c.t.Helper()
	auth, _ := json.Marshal(c.query(c.writer, identity.Address(c.key), "get_frontier", contract, nil))
	path := c.agent
	if contract != "" {
		path += "/" + contract
	}
	resp, err := http.Get(c.url + "/ibc/app/" + path + "?" + url.Values{"action": {"get_frontier"}, "auth": {string(auth)}}.Encode())
	if err != nil {
		c.t.Fatal(err)
	}
	defer resp.Body.Close()
	data, _ := io.ReadAll(resp.Body)
	var f frontierReply
	if err := json.Unmarshal(data, &f); err != nil {
		c.t.Fatalf("get_frontier: %v (%s)", err, data)
	}
	return f
}

func (c *client) getContract(contract string) map[string]any {
	c.t.Helper()
	auth, _ := json.Marshal(c.query(c.writer, identity.Address(c.key), "get_contract", contract, nil))
	resp, err := http.Get(c.url + "/ibc/app/" + c.agent + "/" + contract + "?" +
		url.Values{"action": {"get_contract"}, "auth": {string(auth)}}.Encode())
	if err != nil {
		c.t.Fatal(err)
	}
	defer resp.Body.Close()
	var out map[string]any
	_ = json.NewDecoder(resp.Body).Decode(&out)
	return out
}

// source is an example contract's Solidity source: its one file.
func source(t *testing.T, name string) identity.Sources {
	t.Helper()
	src, err := os.ReadFile("contracts/" + name + ".sol")
	if err != nil {
		t.Fatal(err)
	}
	return identity.Sources{name + ".sol": string(src)}
}

// joinAsGuest asks host, on its node, to let the user join as a guest a
// contract of the example name; it returns the reply of the join.
func (c *client) joinAsGuest(host *client, contract, name string) any {
	c.t.Helper()
	stx := c.sign(identity.KindJoin, contract, map[string]any{"node": c.url, "nodeKey": c.nodeKey,
		"guest": true, "host": host.agent, "sourceHash": identity.SourceHash(source(c.t, name)).Hex()})
	id := c.request("PUT", "join_contract", "", "", map[string]any{"tx": stx.Tx, "signature": stx.Signature,
		"partner": map[string]any{"address": host.url, "agent": host.agent}})
	return c.await(id)["reply"]
}

// A guest of Chat, on another node: it joins without taking part in
// consensus, and its node sends its posts and reads to the host's node.
func TestChatGuest(t *testing.T) {
	alice, bob := newClient(t), newClient(t)
	alice.register()
	bob.register()
	chat, _ := alice.deploy("Chat", map[string]any{"initialTopic": "lunch"})
	expect(t, "alice posts", alice.write(chat, "post", map[string]any{"text": "hi"}), `"0"`)

	expect(t, "bob joins as a guest", bob.joinAsGuest(alice, chat, "Chat"), `true`)
	if s := bob.getContract(chat); s["role"] != "guest" || s["name"] != "Chat" || len(s["hosts"].([]any)) != 1 {
		t.Errorf("bob's contract = %v", s)
	}
	if s := alice.getContract(chat); s["role"] != "partner" {
		t.Errorf("alice's contract = %v", s)
	}

	// Bob posts and reads through alice's node, as himself.
	expect(t, "bob posts", bob.write(chat, "post", map[string]any{"text": "hello from a guest"}), `"1"`)
	expect(t, "bob reads", bob.read(chat, "count", nil), `"2"`)
	latest := alice.read(chat, "latest", map[string]any{"limit": 1}).([]any)[0].(map[string]any)
	if latest["author"] != bob.agent || latest["text"] != "hello from a guest" {
		t.Errorf("latest = %v", latest)
	}
	expect(t, "a guest's bad argument", bob.read(chat, "latest", map[string]any{}), `{"message":"latest: missing argument \"limit\""}`)

	// Bob hears alice's posts.
	data, _ := alice.encode(chat, "post", map[string]any{"text": "welcome"})
	stx := alice.sign(identity.KindCall, chat, map[string]any{"data": data})
	id := alice.request("POST", "contract_write", chat, "post", stx)
	expect(t, "bob hears alice's post", bob.await(id)["reply"], `"2"`)

	// Bob's app posts silently: bob's node signs, under bob's grant.
	chatCode := identity.SourceHash(source(t, "Chat"))
	app, _ := identity.NewP256Key()
	expect(t, "connect bob's app", bob.connectApp(app, chatCode, true, "post(string)"), `true`)
	expect(t, "silent post by a guest", bob.appWrite(app, chat, "post", map[string]any{"text": "from the app"}), `"3"`)
	expect(t, "the app reads", bob.appRead(app, chat, "count", nil), `"4"`)

	// A contract without approve_guest takes no guests.
	counter, _ := alice.deploy("Counter", map[string]any{"start": 1})
	expect(t, "guest of Counter", bob.joinAsGuest(alice, counter, "Counter"), `false`)
	expect(t, "no Counter for bob", bob.getContract(counter), `{}`)

	// Bob leaves: his node forgets the contract.
	leave := bob.sign(identity.KindLeave, chat, map[string]any{})
	expect(t, "bob leaves", bob.await(bob.request("PUT", "leave_contract", chat, "", leave))["reply"], `true`)
	expect(t, "bob's read after leaving", bob.read(chat, "count", nil), `{"message":"no such contract"}`)
	expect(t, "alice's count", alice.read(chat, "count", nil), `"4"`)
}

// move serves the user's node at a new URL, and leaves nothing at the old
// one; the user registers there again. The event stream, already open,
// stays.
func (c *client) move() {
	c.t.Helper()
	srv := httptest.NewServer(c.handler)
	c.t.Cleanup(srv.Close)
	c.gone.Store(true)
	c.url = srv.URL
	c.register()
}

// updateAddress tells the contract's partners the node's new URL.
func (c *client) updateAddress(contract string) any {
	c.t.Helper()
	stx := c.sign(identity.KindUpdateAddress, contract, map[string]any{"node": c.url})
	return c.await(c.request("PUT", "update_address", "", "", stx))["reply"]
}

// joinAsPartner asks host, on its node, to let the user join a contract of
// the example name as a full partner; it returns the reply of the join.
func (c *client) joinAsPartner(host *client, contract, name string) any {
	c.t.Helper()
	stx := c.sign(identity.KindJoin, contract, map[string]any{"node": c.url, "nodeKey": c.nodeKey,
		"sourceHash": identity.SourceHash(source(c.t, name)).Hex()})
	id := c.request("PUT", "join_contract", "", "", map[string]any{"tx": stx.Tx, "signature": stx.Signature,
		"partner": map[string]any{"address": host.url, "agent": host.agent}})
	return c.await(id)["reply"]
}

// post writes a post as c, and returns the request id, for others to await.
func (c *client) post(contract, text string) any {
	c.t.Helper()
	data, _ := c.encode(contract, "post", map[string]any{"text": text})
	stx := c.sign(identity.KindCall, contract, map[string]any{"data": data})
	return c.request("POST", "contract_write", contract, "post", stx)
}

// A partner and a guest move their nodes to new URLs: each tells the
// contract with an update_address, and both keep working.
func TestUpdateAddress(t *testing.T) {
	alice, bob, carol := newClient(t), newClient(t), newClient(t)
	for _, c := range []*client{alice, bob, carol} {
		c.register()
	}
	chat, _ := alice.deploy("Chat", map[string]any{"initialTopic": "lunch"})
	expect(t, "bob joins as a partner", bob.joinAsPartner(alice, chat, "Chat"), `true`)
	expect(t, "carol joins as a guest", carol.joinAsGuest(alice, chat, "Chat"), `true`)

	// Bob, a partner, moves.
	bob.move()
	expect(t, "bob updates his address", bob.updateAddress(chat), `true`)
	id := alice.post(chat, "from alice")
	expect(t, "bob hears alice", bob.await(id)["reply"], `"0"`)
	id = bob.post(chat, "from bob")
	expect(t, "alice hears bob", alice.await(id)["reply"], `"1"`)

	// Carol, a guest, moves.
	carol.move()
	expect(t, "carol updates her address", carol.updateAddress(chat), `true`)
	id = alice.post(chat, "to carol")
	expect(t, "carol hears alice", carol.await(id)["reply"], `"2"`)
	expect(t, "carol posts", carol.write(chat, "post", map[string]any{"text": "from carol"}), `"3"`)
	expect(t, "bob reads", bob.read(chat, "count", nil), `"4"`)

	// A guest updates its address, not its key.
	other, _ := crypto.GenerateKey()
	rotate := carol.sign(identity.KindRotateKey, chat, map[string]any{"node": carol.url, "nodeKey": identity.Address(other).Hex()})
	if got := carol.request("PUT", "rotate_key", "", "", rotate); !strings.Contains(fmt.Sprint(got), "leave, and join again") {
		t.Errorf("a guest's rotate_key: %v", got)
	}
}

// sendJoin sends the user's join, through host's node, and returns its id
// without waiting for the outcome.
func (c *client) sendJoin(host *client, contract, name string, guest bool) any {
	c.t.Helper()
	body := map[string]any{"node": c.url, "nodeKey": c.nodeKey, "sourceHash": identity.SourceHash(source(c.t, name)).Hex()}
	if guest {
		body["guest"], body["host"] = true, host.agent
	}
	stx := c.sign(identity.KindJoin, contract, body)
	return c.request("PUT", "join_contract", "", "", map[string]any{"tx": stx.Tx, "signature": stx.Signature,
		"partner": map[string]any{"address": host.url, "agent": host.agent}})
}

// A joining node that is down when the members welcome it still joins once
// it is back: the welcome is not lost for good.
func TestJoinSurvivesLostWelcome(t *testing.T) {
	t.Skip("open issue: a lost welcome (docs/open-issues.md)")
	for _, guest := range []bool{false, true} {
		name := map[bool]string{false: "partner", true: "guest"}[guest]
		t.Run(name, func(t *testing.T) {
			alice, bob := newClient(t), newClient(t)
			alice.register()
			bob.register()
			chat, _ := alice.deploy("Chat", map[string]any{"initialTopic": "lunch"})

			// Bob's node sends the join, then is down for other nodes: the
			// members decide while it cannot hear them.
			bob.offline.Store(true)
			id := bob.sendJoin(alice, chat, "Chat", guest)
			expect(t, "alice decides", alice.await(id)["reply"], `true`)
			time.Sleep(500 * time.Millisecond) // the welcome is sent, and refused
			bob.offline.Store(false)

			expect(t, "bob's join completes", bob.await(id)["reply"], `true`)
			id = alice.post(chat, "after the join")
			expect(t, "alice's post", alice.await(id)["reply"], `"0"`)
			expect(t, "bob reads", bob.read(chat, "count", nil), `"1"`)
		})
	}
}

// A guest whose node accepts connections but never answers (a suspended
// phone) must not hold up what the host sends to anyone else.
func TestSilentGuestDoesNotDelayOthers(t *testing.T) {
	alice, bob, carol := newClient(t), newClient(t), newClient(t)
	for _, c := range []*client{alice, bob, carol} {
		c.register()
	}
	chat, _ := alice.deploy("Chat", map[string]any{"initialTopic": "lunch"})
	expect(t, "bob joins as a guest", bob.joinAsGuest(alice, chat, "Chat"), `true`)
	expect(t, "carol joins as a guest", carol.joinAsGuest(alice, chat, "Chat"), `true`)

	bob.hang.Store(true)
	for i := range 3 {
		data, _ := alice.encode(chat, "post", map[string]any{"text": fmt.Sprint("post ", i)})
		stx := alice.sign(identity.KindCall, chat, map[string]any{"data": data})
		id := alice.request("POST", "contract_write", chat, "post", stx)
		start := time.Now()
		expect(t, "carol hears alice's post", carol.await(id)["reply"], fmt.Sprintf(`"%d"`, i))
		if d := time.Since(start); d > 2*time.Second {
			t.Errorf("post %d reached carol after %v", i, d)
		}
	}
}

// publicRead is anyone's read of a public contract: no key, no signature.
func publicRead(t *testing.T, nodeURL, agent, contract, method string, values map[string]any) any {
	t.Helper()
	raw, _ := json.Marshal(values)
	resp, err := http.Get(nodeURL + "/ibc/app/" + agent + "/" + contract + "/" + method + "?" +
		url.Values{"action": {"public_read"}, "values": {string(raw)}}.Encode())
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	dec := json.NewDecoder(resp.Body)
	dec.UseNumber()
	var out any
	if err := dec.Decode(&out); err != nil {
		t.Fatal(err)
	}
	return out
}

// setPublic makes the user's copy of a contract public, or not, signed by the root.
func (c *client) setPublic(contract string, public bool) any {
	c.t.Helper()
	sp, err := identity.SignPublish(identity.Publish{Agent: identity.Address(c.key), Contract: contract, Public: public,
		Time: uint64(time.Now().UnixMilli()), Nonce: identity.NewNonce()}, c.writer)
	if err != nil {
		c.t.Fatal(err)
	}
	return c.request("PUT", "set_public", contract, "", sp)
}

// A public Chat: anyone reads its topic and its number of messages, without
// signing in; the messages themselves need a signed read.
func TestChatPublic(t *testing.T) {
	alice, bob := newClient(t), newClient(t)
	alice.register()
	bob.register()
	chat, _ := alice.deploy("Chat", map[string]any{"initialTopic": "lunch"})
	expect(t, "alice posts", alice.write(chat, "post", map[string]any{"text": "hi"}), `"0"`)

	expect(t, "private by default", publicRead(t, alice.url, alice.agent, chat, "topic", nil),
		fmt.Sprintf(`{"message":"agent %s has no public contract %s"}`, alice.agent, chat))
	expect(t, "alice makes it public", alice.setPublic(chat, true), `true`)
	expect(t, "anyone reads the topic", publicRead(t, alice.url, alice.agent, chat, "topic", nil), `"lunch"`)
	expect(t, "anyone counts", publicRead(t, alice.url, alice.agent, chat, "count", nil), `"1"`)
	expect(t, "but not the messages", publicRead(t, alice.url, alice.agent, chat, "latest", map[string]any{"limit": 1}),
		`{"error":"execution reverted: sign in to read the messages"}`)
	expect(t, "nor posts", publicRead(t, alice.url, alice.agent, chat, "post", map[string]any{"text": "spam"}),
		`{"message":"post changes state: a public read runs only view and pure functions"}`)
	if latest := alice.read(chat, "latest", map[string]any{"limit": 1}).([]any); len(latest) != 1 {
		t.Errorf("alice's signed read of latest = %v", latest)
	}

	// A guest keeps no copy, so has none to make public.
	expect(t, "bob joins as a guest", bob.joinAsGuest(alice, chat, "Chat"), `true`)
	expect(t, "a guest's publish", bob.setPublic(chat, true), `{"message":"a guest has no copy of the contract to make public"}`)

	expect(t, "alice makes it private", alice.setPublic(chat, false), `false`)
	expect(t, "private again", publicRead(t, alice.url, alice.agent, chat, "count", nil),
		fmt.Sprintf(`{"message":"agent %s has no public contract %s"}`, alice.agent, chat))
}
