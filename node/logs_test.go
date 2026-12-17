package node

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/ouripoupko/ibc-go/identity"
)

// A contract's events: on the event stream, decoded, and their history with
// get_logs.
func TestContractLogs(t *testing.T) {
	a := startNode(t, Config{})
	alice := newUser(t)
	events := openStream(t, a.URL, alice, "")
	alice.register(t, a, events)
	cid := alice.deploy(t, a, events, "Coin", "", map[string]any{"supply": 1000})
	bob := newUser(t)
	pay := func(amount int) map[string]any {
		t.Helper()
		stx := alice.sign(t, a, identity.KindCall, cid, map[string]any{
			"data": calldata(t, "Coin", "transfer", map[string]any{"to": bob.id, "amount": amount})})
		id := call(t, a.URL, "POST", alice.id, "contract_write", cid, "transfer", stx)
		return events.waitFor(t, id)
	}

	ev := pay(300)
	logs, _ := ev["logs"].([]any)
	if len(logs) != 1 {
		t.Fatalf("payment event = %v", ev)
	}
	l := logs[0].(map[string]any)
	args, _ := l["args"].(map[string]any)
	if l["event"] != "Transfer" || args["from"] != alice.id || args["to"] != bob.id || args["amount"] != "300" {
		t.Fatalf("payment log = %v", l)
	}
	if ev := pay(5000); ev["error"] == nil || ev["logs"] != nil {
		t.Fatalf("refused payment event = %v", ev)
	}
	pay(1)

	getLogs := func(sq identity.SignedQuery) any {
		t.Helper()
		return call(t, a.URL, "POST", alice.id, "get_logs", cid, "", sq)
	}
	// Payments to bob, by the event's name and the receiver's topic.
	bobTopic := "0x000000000000000000000000" + strings.ToLower(bob.id[2:])
	page := getLogs(alice.query(t, "get_logs", alice.id, cid, map[string]any{
		"event": "Transfer", "topics": []any{nil, nil, bobTopic}})).(map[string]any)
	got, _ := page["logs"].([]any)
	if len(got) != 2 || page["more"] != false || fmt.Sprint(page["logs_from"]) != "1" || fmt.Sprint(page["next"]) != "5" {
		t.Fatalf("get_logs = %v", page)
	}
	first := got[0].(map[string]any)
	if fmt.Sprint(first["index"]) != "2" || first["agent"] != alice.id || first["tx"] == "" || first["timestamp"] == "" ||
		first["args"].(map[string]any)["amount"] != "300" {
		t.Fatalf("first payment = %v", first)
	}
	// Everything, a page at a time: the mint at the deploy comes first.
	page = getLogs(alice.query(t, "get_logs", alice.id, cid, map[string]any{"limit": 1})).(map[string]any)
	if got, _ := page["logs"].([]any); len(got) != 1 || fmt.Sprint(got[0].(map[string]any)["index"]) != "1" || page["more"] != true || fmt.Sprint(page["next"]) != "2" {
		t.Fatalf("first page = %v", page)
	}

	refused := func(what string, got any, want string) {
		t.Helper()
		if !strings.Contains(fmt.Sprint(got), want) {
			t.Fatalf("%s: got %v, want an error with %q", what, got, want)
		}
	}
	refused("an event the source lacks", getLogs(alice.query(t, "get_logs", alice.id, cid, map[string]any{"event": "Missing"})), "no single event")
	refused("a short topic", getLogs(alice.query(t, "get_logs", alice.id, cid, map[string]any{"topics": []any{"0x01"}})), "32-byte")
	refused("a query for another action", getLogs(alice.query(t, "contract_read", alice.id, cid, nil)), "sent to get_logs")
	if got := call(t, a.URL, "POST", alice.id, "get_logs", "missing", "",
		alice.query(t, "get_logs", alice.id, "missing", nil)); fmt.Sprint(got) != "map[message:no such contract]" {
		t.Fatalf("get_logs of a missing contract = %v", got)
	}

	// A node that joins applies the history it receives, and keeps its logs
	// from the deploy on.
	b := startNode(t, Config{})
	eb := openStream(t, b.URL, bob, "")
	bob.register(t, b, eb)
	bob.join(t, b, a, alice, cid, "Coin")
	if ev := eb.waitAction(t, "join_contract"); ev["reply"] != true {
		t.Fatalf("bob's join = %v", ev)
	}
	deadline := time.Now().Add(10 * time.Second)
	for {
		page = call(t, b.URL, "POST", bob.id, "get_logs", cid, "", bob.query(t, "get_logs", bob.id, cid, nil)).(map[string]any)
		if got, _ := page["logs"].([]any); len(got) == 3 && fmt.Sprint(page["logs_from"]) == "1" {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("the joiner's get_logs = %v", page)
		}
		time.Sleep(50 * time.Millisecond)
	}

	// A guest's node keeps no copy: a host reads the logs of its copy, and
	// the guest's node decodes them.
	c := startNode(t, Config{})
	carol := newUser(t)
	ec := openStream(t, c.URL, carol, "")
	carol.register(t, c, ec)
	stx := carol.sign(t, c, identity.KindJoin, cid, map[string]any{"node": c.URL, "nodeKey": c.NodeKey(), "profile": "",
		"sourceHash": identity.SourceHash(readSource(t, "Coin")).Hex(), "guest": true, "host": alice.id})
	call(t, c.URL, "PUT", carol.id, "join_contract", "", "", map[string]any{"tx": stx.Tx, "signature": stx.Signature,
		"partner": map[string]any{"address": a.URL, "agent": alice.id}})
	if ev := ec.waitAction(t, "join_contract"); ev["reply"] != true {
		t.Fatalf("carol's guest join = %v", ev)
	}
	page = call(t, c.URL, "POST", carol.id, "get_logs", cid, "", carol.query(t, "get_logs", carol.id, cid, map[string]any{
		"event": "Transfer", "topics": []any{nil, nil, bobTopic}})).(map[string]any)
	if got, _ := page["logs"].([]any); len(got) != 2 || fmt.Sprint(page["logs_from"]) != "1" ||
		got[0].(map[string]any)["args"].(map[string]any)["amount"] != "300" {
		t.Fatalf("the guest's get_logs = %v", page)
	}
	refused("a guest's bad filter", call(t, c.URL, "POST", carol.id, "get_logs", cid, "",
		carol.query(t, "get_logs", carol.id, cid, map[string]any{"event": "Missing"})), "no single event")

	// An app hears the events of the contracts it has a permission for.
	app, _ := identity.NewP256Key()
	appQuery := func() identity.SignedQuery {
		return alice.queryWith(t, identity.P256Signer{Key: app}, "get_logs", alice.id, cid, nil)
	}
	refused("an app alice did not connect", getLogs(appQuery()), "nor an app it connected")
	alice.connectApp(t, a, app, identity.SourceHash(readSource(t, "Registry")), true)
	refused("an app for another source", getLogs(appQuery()), "needs your approval")
	alice.connectApp(t, a, app, identity.SourceHash(readSource(t, "Coin")), true)
	if page, ok := getLogs(appQuery()).(map[string]any); !ok || len(page["logs"].([]any)) != 3 {
		t.Fatalf("the app's get_logs = %v", page)
	}
}
