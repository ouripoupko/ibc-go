package identity

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"encoding/json"
	"flag"
	"math/big"
	"os"
	"testing"

	ethcommon "github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/common/hexutil"
	"github.com/ethereum/go-ethereum/crypto"
)

var update = flag.Bool("update", false, "rewrite testdata/vectors.json")

// vector is a message and the digest Go computes for it. The JavaScript
// client's test (js/test/keys.test.mjs) checks that it computes the same.
type vector struct {
	Type    string         `json:"type"`
	Message map[string]any `json:"message"`
	Digest  string         `json:"digest"`
}

type keyVector struct {
	PublicKey string `json:"publicKey"`
	Address   string `json:"address"`
}

func p256FromScalar(d int64) *ecdsa.PrivateKey {
	k := new(ecdsa.PrivateKey)
	k.Curve = elliptic.P256()
	k.D = big.NewInt(d)
	k.X, k.Y = k.Curve.ScalarBaseMult(k.D.Bytes()) //nolint:staticcheck // a fixed test key
	return k
}

// TestVectors keeps testdata/vectors.json, shared with the JavaScript test,
// equal to what Go computes. Run with -update after changing a type.
func TestVectors(t *testing.T) {
	secp, _ := crypto.HexToECDSA(testKeyHex)
	p256 := p256FromScalar(12345)
	agent := RootAddress(secp)
	node := ethcommon.HexToAddress("0x57E3339B18e36035656375139A5e66B19dc7D60d")

	tx := testTx(agent)
	reg := Registration{Agent: agent, Node: "https://ibc.example.com", NodeKey: node, Credential: []byte{0xca, 0xfe}, Nonce: "n1"}
	q := Query{Agent: agent, Action: "contract_read", Target: agent.Hex(), Contract: "0xabc",
		Body: `{"method":"count","values":{}}`, Time: 1789000000, Nonce: "n2"}
	grant := Grant{Agent: agent, NodeKey: node, SourceHash: crypto.Keccak256Hash([]byte("code")),
		Kind: KindCall, Function: "post(string)", Nonce: "n3"}
	deployGrant := Grant{Agent: agent, NodeKey: node, SourceHash: crypto.Keccak256Hash([]byte("code")),
		Kind: KindDeploy, Nonce: "n3d"}
	consent := Consent{Agent: agent, App: "https://app.example", AppKey: PublicKey(p256),
		SourceHash: crypto.Keccak256Hash([]byte("code")), Read: true, Public: true, Deploy: true, Join: true, Leave: true,
		Functions: []string{"post(string)"}, Nonce: "n4"}
	everything := Consent{Agent: agent, App: "https://ibc.example.com", AppKey: PublicKey(p256), Read: true,
		Functions: []string{}, Nonce: "n5"}

	var vectors []vector
	add := func(typ string, msg any, digest ethcommon.Hash, err error) {
		if err != nil {
			t.Fatal(err)
		}
		raw, _ := json.Marshal(msg)
		var m map[string]any
		_ = json.Unmarshal(raw, &m)
		vectors = append(vectors, vector{Type: typ, Message: m, Digest: digest.Hex()})
	}
	h, err := tx.Hash()
	add("Transaction", tx, h, err)
	h, err = reg.Hash()
	add("Registration", reg, h, err)
	h, err = q.Hash()
	add("Query", q, h, err)
	h, err = grant.Hash()
	add("Grant", grant, h, err)
	h, err = deployGrant.Hash()
	add("Grant", deployGrant, h, err)
	h, err = consent.Hash()
	add("Consent", consent, h, err)
	h, err = everything.Hash()
	add("Consent", everything, h, err)
	device := Device{Agent: agent, App: "https://app.example", AppKey: PublicKey(p256), Nonce: "n6"}
	h, err = device.Hash()
	add("Device", device, h, err)
	publish := Publish{Agent: agent, Contract: "0x67bb", Public: true, Time: 1700000000, Nonce: "n7"}
	h, err = publish.Hash()
	add("Publish", publish, h, err)
	// Merkle trees of 1 to 5 leaves: the root and each leaf's proof.
	type treeVector struct {
		Leaves []ethcommon.Hash   `json:"leaves"`
		Root   ethcommon.Hash     `json:"root"`
		Proofs [][]ethcommon.Hash `json:"proofs"`
	}
	trees := []treeVector{}
	for n := 1; n <= 5; n++ {
		leaves := make([]ethcommon.Hash, n)
		for i := range leaves {
			leaves[i] = crypto.Keccak256Hash([]byte{byte(i)})
		}
		root, proofs := MerkleTree(leaves)
		for i := range proofs {
			if proofs[i] == nil {
				proofs[i] = []ethcommon.Hash{}
			}
		}
		trees = append(trees, treeVector{Leaves: leaves, Root: root, Proofs: proofs})
	}

	keys := []keyVector{}
	for _, k := range []*ecdsa.PrivateKey{secp, p256} {
		a, err := AddressOf(PublicKey(k))
		if err != nil {
			t.Fatal(err)
		}
		keys = append(keys, keyVector{PublicKey: hexutil.Encode(PublicKey(k)), Address: a.Hex()})
	}

	type sourceVector struct {
		Files Sources `json:"files"`
		Hash  string  `json:"hash"`
	}
	sources := []sourceVector{}
	for _, files := range []Sources{
		{"Counter.sol": "contract Counter {}\n"},
		{"Main.sol": "import \"./lib/Util.sol\";\ncontract Main {}\n", "lib/Util.sol": "library Util {}\n", "z/Last.sol": "// ünïcode content\n"},
		// Names as Solidity takes them. U+FF21 sorts before U+1F600 by UTF-8
		// bytes, but after it by UTF-16 code units (JavaScript's default).
		{"@openzeppelin/contracts/A.sol": "a", "my file.sol": "b", "\uFF21.sol": "c", "\U0001F600.sol": "d"},
	} {
		sources = append(sources, sourceVector{Files: files, Hash: SourceHash(files).Hex()})
	}

	got, _ := json.MarshalIndent(map[string]any{"messages": vectors, "keys": keys, "sources": sources, "trees": trees}, "", "  ")
	got = append(got, '\n')
	const path = "testdata/vectors.json"
	if *update {
		if err := os.WriteFile(path, got, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	want, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("%v (run go test ./identity -run TestVectors -update)", err)
	}
	if string(got) != string(want) {
		t.Fatal("testdata/vectors.json is out of date: run go test ./identity -run TestVectors -update")
	}
}
