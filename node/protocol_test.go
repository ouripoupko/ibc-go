package node

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/ethereum/go-ethereum/crypto"

	"github.com/ouripoupko/ibc-go/execution"
	"github.com/ouripoupko/ibc-go/identity"
)

// Protocol versions: a node says which it runs, refuses a deploy of another,
// and refuses node messages of another version than its copy of the
// contract. Partners of one version share a contract (the other tests).
func TestProtocolVersions(t *testing.T) {
	a := startNode(t, Config{})
	alice := newUser(t)
	events := openStream(t, a.URL, alice, "")
	alice.register(t, a, events)

	info := call(t, a.URL, "GET", "", "node_info", "", "", nil).(map[string]any)
	if fmt.Sprint(info["protocolVersion"]) != fmt.Sprint(execution.ProtocolVersion) ||
		fmt.Sprint(info["minProtocolVersion"]) != fmt.Sprint(execution.MinProtocolVersion) {
		t.Fatalf("node_info = %v, want protocol versions %d to %d", info, execution.MinProtocolVersion, execution.ProtocolVersion)
	}

	refused := func(what string, got any, want string) {
		t.Helper()
		if !strings.Contains(fmt.Sprint(got), want) {
			t.Fatalf("%s: got %v, want an error with %q", what, got, want)
		}
	}
	deploy := func(version uint64) any {
		c := readTestdata(t, "Registry")
		stx := alice.sign(t, a, identity.KindDeploy, "", map[string]any{
			"name": "my-Registry", "contract": c.key, "protocolVersion": version, "profile": "", "code": c.code,
			"args": c.args(t, map[string]any{"initialName": "v", "start": 0}), "abis": c.abis, "membership": c.membership,
			"node": a.URL, "nodeKey": a.NodeKey(), "source": readSource(t, "Registry"), "compiler": testCompiler,
		})
		return call(t, a.URL, "PUT", alice.id, "deploy_contract", "", "", stx)
	}
	refused("a deploy of a version the node does not run", deploy(execution.ProtocolVersion+1), "protocol version")

	cid, ok := deploy(execution.ProtocolVersion).(string)
	if !ok {
		t.Fatalf("a deploy of the node's version: %v", cid)
	}
	if ev := events.waitFor(t, cid); ev["reply"] != true {
		t.Fatalf("deploy event = %v", ev)
	}

	// Node to node: a message is checked against the version of the
	// contract here before anything else.
	stranger, _ := crypto.GenerateKey()
	send := func(msg map[string]any) any {
		raw, _ := json.Marshal(msg)
		now := uint64(time.Now().Unix())
		hash := crypto.Keccak256Hash([]byte(fmt.Sprintf("ibc a2a v1\n%s\n%s\n%d\n", alice.id, cid, now)), raw)
		sig, _ := identity.SignHash(hash, stranger)
		return call(t, a.URL, "PUT", alice.id, "a2a_consent", cid, "", map[string]any{"msg": json.RawMessage(raw),
			"node": identity.Address(stranger).Hex(), "time": now, "signature": "0x" + fmt.Sprintf("%x", sig)})
	}
	refused("a message of another version", send(map[string]any{"type": "get_ledger", "protocol": execution.ProtocolVersion + 1}),
		"protocol version")
	refused("a message from a node that runs other versions",
		send(map[string]any{"type": "get_ledger", "minProtocol": execution.ProtocolVersion + 1, "maxProtocol": execution.ProtocolVersion + 2}),
		"protocol version")
	// Of the contract's version, or of a node that runs it, or of a node
	// from before versions: it goes on to the next check.
	for _, msg := range []map[string]any{
		{"type": "get_ledger", "protocol": execution.ProtocolVersion},
		{"type": "get_ledger", "minProtocol": execution.MinProtocolVersion, "maxProtocol": execution.ProtocolVersion},
		{"type": "get_ledger"},
	} {
		refused(fmt.Sprintf("message %v", msg), send(msg), "serves no member")
	}
}
