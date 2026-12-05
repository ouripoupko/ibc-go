package identity

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	ethcommon "github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/crypto"
)

// A fixed key, so the digest below can be cross-checked with other EIP-712
// implementations (ethers.js produces the same values).
const testKeyHex = "4c0883a69102937d6231471b5dbb6204fe5129617082792ae468d01a3f362318"

func testTx(agent ethcommon.Address) Transaction {
	return Transaction{
		Contract:         "0xchat",
		Kind:             KindCall,
		Agent:            agent,
		Nonce:            "00112233445566778899aabbccddeeff",
		Body:             `{"data":"0x7cf5dab00000000000000000000000000000000000000000000000000000000000000005"}`,
		AgentPointers:    []ethcommon.Hash{crypto.Keccak256Hash([]byte("a1")), crypto.Keccak256Hash([]byte("a2"))},
		ContractPointers: []ethcommon.Hash{crypto.Keccak256Hash([]byte("c1"))},
		SourceHash:       crypto.Keccak256Hash([]byte("code")),
		Selector:         "0x7cf5dab0",
		Salts: Salts{Contract: crypto.Keccak256Hash([]byte("s1")), Method: crypto.Keccak256Hash([]byte("s2")),
			Data: crypto.Keccak256Hash([]byte("s3"))},
	}
}

// TestTransactionIDUnchanged: a transaction's id is its EIP-712 digest,
// whoever signs it. The JavaScript client computes the same (vectors.json).
func TestTransactionIDUnchanged(t *testing.T) {
	key, _ := crypto.HexToECDSA(testKeyHex)
	id, err := testTx(RootAddress(key)).Hash()
	if err != nil {
		t.Fatal(err)
	}
	if got, want := id.Hex(), "0x7a2019cb876a904d877568afdba6799f899f1733b8ecf2cca5634578aec6c670"; got != want {
		t.Fatalf("id %s, want %s", got, want)
	}
}

// TestLayers: each layer of a transaction is hashed into the one above, so
// its id depends on a hidden layer only through that layer's hash: the outer
// fields and the hash of the contract layer give the id, and every layer,
// with its salt, gives the hash of the layer above.
func TestLayers(t *testing.T) {
	key, _ := crypto.HexToECDSA(testKeyHex)
	tx := testTx(RootAddress(key))
	td := tx.TypedData()
	contract := td.Message["contract"].(map[string]any)
	method := contract["method"].(map[string]any)
	data := method["data"].(map[string]any)
	hash := func(typ string, msg map[string]any) []byte {
		h, err := td.HashStruct(typ, msg)
		if err != nil {
			t.Fatal(err)
		}
		return h
	}
	enc := func(typ string, fields ...[]byte) []byte {
		out := append([]byte{}, td.TypeHash(typ)...)
		for _, f := range fields {
			out = append(out, f...)
		}
		return crypto.Keccak256(out)
	}
	str := func(s string) []byte { return crypto.Keccak256([]byte(s)) }
	list := func(hs []ethcommon.Hash) []byte {
		var all []byte
		for _, h := range hs {
			all = append(all, h[:]...)
		}
		return crypto.Keccak256(all)
	}
	dataHash := hash("Data", data)
	if got := enc("Data", tx.Salts.Data[:], str(tx.Body)); string(got) != string(dataHash) {
		t.Fatal("the data layer")
	}
	methodHash := enc("Method", tx.Salts.Method[:], str(tx.Selector), dataHash)
	if string(methodHash) != string(hash("Method", method)) {
		t.Fatal("the method layer: its hash holds the data layer's hash")
	}
	contractHash := enc("Contract", tx.Salts.Contract[:], tx.SourceHash[:], str(tx.Contract), methodHash)
	if string(contractHash) != string(hash("Contract", contract)) {
		t.Fatal("the contract layer: its hash holds the method layer's hash")
	}
	outer := enc("Transaction", ethcommon.LeftPadBytes(tx.Agent[:], 32), str(tx.Kind), str(tx.Nonce),
		list(tx.AgentPointers), list(tx.ContractPointers), contractHash)
	domain, err := td.HashStruct("EIP712Domain", td.Domain.Map())
	if err != nil {
		t.Fatal(err)
	}
	id, _ := tx.Hash()
	if got := crypto.Keccak256Hash([]byte{0x19, 0x01}, domain, outer); got != id {
		t.Fatalf("the id from the outer layer: %s, want %s", got.Hex(), id.Hex())
	}
	// A salt changes the hash of its layer, and so the id.
	salted := tx
	salted.Salts.Data[0] ^= 1
	if other, _ := salted.Hash(); other == id {
		t.Fatal("the data layer's salt does not change the id")
	}
}

func TestTransactionChecks(t *testing.T) {
	root, _ := crypto.GenerateKey()
	agent := RootAddress(root)
	write := Secp256k1Signer{Key: root} // the root key signs transactions
	code := crypto.Keccak256Hash([]byte("code"))
	cases := map[string]Transaction{
		"unknown kind":          {Kind: "mint", Contract: "c", Agent: agent, Body: "{}", SourceHash: code},
		"deploy with contract":  {Kind: KindDeploy, Contract: "c", Agent: agent, Body: `{"code":"60","abi":[],"node":"u","nodeKey":"0x0000000000000000000000000000000000000001"}`},
		"call without contract": {Kind: KindCall, Agent: agent, Body: `{"data":"0x12345678"}`},
		"call without data":     {Kind: KindCall, Contract: "c", Agent: agent, Body: `{}`},
		"call with short data":  {Kind: KindCall, Contract: "c", Agent: agent, Body: `{"data":"0x1234"}`},
		"join without key":      {Kind: KindJoin, Contract: "c", Agent: agent, Body: `{"node":"u"}`},
		"join without source":   {Kind: KindJoin, Contract: "c", Agent: agent, Body: `{"node":"u","nodeKey":"0x0000000000000000000000000000000000000001"}`},
		"deploy without source": {Kind: KindDeploy, Agent: agent, Body: `{"code":"60","abi":[],"node":"u","nodeKey":"0x0000000000000000000000000000000000000001"}`},
		"bad JSON":              {Kind: KindCall, Contract: "c", Agent: agent, Body: `{`, SourceHash: code},
		"no source hash":        {Kind: KindCall, Contract: "c", Agent: agent, Body: `{"data":"0x12345678"}`},
		"another selector":      {Kind: KindCall, Contract: "c", Agent: agent, Body: `{"data":"0x12345678"}`, SourceHash: code, Selector: "0x87654321"},
		"a selector in a leave": {Kind: KindLeave, Contract: "c", Agent: agent, Body: `{}`, SourceHash: code, Selector: "0x12345678"},
		"join of another source": {Kind: KindJoin, Contract: "c", Agent: agent, SourceHash: code,
			Body: `{"node":"u","nodeKey":"0x0000000000000000000000000000000000000001","sourceHash":"0x0000000000000000000000000000000000000000000000000000000000000002"}`},
		"deploy with contract pointers": {Kind: KindDeploy, Agent: agent, ContractPointers: []ethcommon.Hash{code},
			Body: `{"contract":"C","code":"60","abis":{"C":[]},"node":"u","nodeKey":"0x0000000000000000000000000000000000000001","source":{"C.sol":"contract C {}"},"compiler":{"version":"x"}}`},
	}
	for name, tx := range cases {
		stx, err := SignTx(tx, write)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := stx.Verify(); err == nil {
			t.Errorf("%s: accepted", name)
		} else {
			t.Logf("%s: %v", name, err)
		}
	}
	ok := Transaction{Kind: KindCall, Contract: "c", Agent: agent, Nonce: NewNonce(), SourceHash: code,
		Body: `{"to":"0x00000000000000000000000000000000000000aa","data":"0x7cf5dab00000000000000000000000000000000000000000000000000000000000000005"}`}
	stx, _ := SignTx(ok, write)
	if _, err := stx.Verify(); err != nil {
		t.Fatal(err)
	}
	body, _ := ok.ParseBody()
	if c := body.(*CallBody); c.To == nil || *c.To != ethcommon.HexToAddress("0xaa") || len(c.Data) != 36 {
		t.Fatalf("call = %+v", c)
	}
}

func TestRegistration(t *testing.T) {
	key, _ := crypto.GenerateKey()
	node, _ := crypto.GenerateKey()
	reg := Registration{Agent: RootAddress(key), Node: "http://n", NodeKey: Address(node), Nonce: NewNonce()}
	sr, err := SignRegistration(reg, Secp256k1Signer{Key: key})
	if err != nil {
		t.Fatal(err)
	}
	if _, signer, err := sr.Verify(); err != nil || signer.Agent != reg.Agent {
		t.Fatal(signer, err)
	}
	sr.Registration.Node = "http://evil"
	if _, _, err := sr.Verify(); !errors.Is(err, ErrBadSignature) {
		t.Fatalf("tampered registration: %v", err)
	}
	// Only the root key registers: not the node, even under a grant.
	cert, _ := CertifyGrant(Grant{Agent: reg.Agent, NodeKey: Address(node), SourceHash: ethcommon.HexToHash("0x01"),
		Kind: KindCall, Function: "m()", Nonce: "n"}, Secp256k1Signer{Key: key})
	byNode, _ := SignRegistration(reg, Secp256k1Signer{Key: node, Cert: cert})
	if _, _, err := byNode.Verify(); err == nil || !strings.Contains(err.Error(), "signed by the root key") {
		t.Fatalf("registration by the node: %v", err)
	}
}

func TestNodeKey(t *testing.T) {
	path := filepath.Join(t.TempDir(), "nodekey")
	k1, err := LoadOrCreateNodeKey(path)
	if err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0o600 {
		t.Errorf("node key file mode %v, want 0600", info.Mode().Perm())
	}
	k2, err := LoadOrCreateNodeKey(path)
	if err != nil {
		t.Fatal(err)
	}
	if Address(k1) != Address(k2) {
		t.Fatal("node key changed on reload")
	}
}
