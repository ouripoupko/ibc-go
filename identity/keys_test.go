package identity

import (
	"bytes"
	"crypto/ecdsa"
	"encoding/json"
	"os"
	"strings"
	"testing"

	ethcommon "github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/common/hexutil"
	"github.com/ethereum/go-ethereum/crypto"
	"github.com/ethereum/go-ethereum/rlp"
)

// keys is one agent's keys: a passkey root, and its node's key with a grant
// for two functions of one contract code.
type keys struct {
	agent    ethcommon.Address
	root     WebAuthnSigner
	nodeKey  *ecdsa.PrivateKey
	node     Secp256k1Signer // the node, signing under the grant for post(string)
	codeHash ethcommon.Hash
}

// grant is a grant for k's node, for k's source, certified by k's root.
func (k keys) grant(t *testing.T, kind, function string) *Certificate {
	t.Helper()
	cert, err := CertifyGrant(Grant{Agent: k.agent, NodeKey: Address(k.nodeKey), SourceHash: k.codeHash,
		Kind: kind, Function: function, Nonce: NewNonce()}, k.root)
	if err != nil {
		t.Fatal(err)
	}
	return cert
}

func newKeys(t *testing.T) keys {
	t.Helper()
	rootKey, _ := NewP256Key()
	agent, err := AddressOf(PublicKey(rootKey))
	if err != nil {
		t.Fatal(err)
	}
	root := WebAuthnSigner{Key: rootKey, RPID: "node.example"}
	nodeKey, _ := crypto.GenerateKey()
	codeHash := chatCode
	k := keys{agent: agent, root: root, nodeKey: nodeKey, codeHash: codeHash}
	k.node = Secp256k1Signer{Key: nodeKey, Cert: k.grant(t, KindCall, "post(string)")}
	return k
}

func sign(t *testing.T, s KeySigner, digest ethcommon.Hash) Envelope {
	t.Helper()
	env, err := s.SignDigest(digest)
	if err != nil {
		t.Fatal(err)
	}
	return env
}

var digest = crypto.Keccak256Hash([]byte("a message"))

// call is a call of the function with this signature, without arguments.
// chatCode is the source hash of the test contract 0xchat (newKeys's codeHash).
var chatCode = crypto.Keccak256Hash([]byte("chat code"))

func call(agent ethcommon.Address, signature string) Transaction {
	return Transaction{Contract: "0xchat", Kind: KindCall, Agent: agent, Nonce: NewNonce(),
		Body: `{"data":"` + hexutil.Encode(Selector(signature)) + `"}`, SourceHash: chatCode}
}

// An address is the keccak256 of the public key's coordinates, for both
// curves: secp256k1 addresses are Ethereum's, unchanged.
func TestAddressOf(t *testing.T) {
	key, _ := crypto.HexToECDSA(testKeyHex)
	addr, err := AddressOf(PublicKey(key))
	if err != nil || addr != crypto.PubkeyToAddress(key.PublicKey) {
		t.Fatalf("secp256k1 address %s, want %s (%v)", addr.Hex(), crypto.PubkeyToAddress(key.PublicKey).Hex(), err)
	}
	p, _ := NewP256Key()
	pub := PublicKey(p)
	addr, _ = AddressOf(pub)
	if addr != ethcommon.BytesToAddress(crypto.Keccak256(pub[1:])[12:]) {
		t.Fatal("p256 address")
	}
	if _, err := AddressOf(pub[1:]); err == nil {
		t.Fatal("a 64-byte key was accepted")
	}
}

// Each scheme verifies its own signatures and refuses a changed message.
func TestSchemes(t *testing.T) {
	secp, _ := crypto.GenerateKey()
	p, _ := NewP256Key()
	w, _ := NewP256Key()
	for name, s := range map[string]KeySigner{
		SchemeSecp256k1: Secp256k1Signer{Key: secp},
		SchemeP256:      P256Signer{Key: p},
		SchemeWebAuthn:  WebAuthnSigner{Key: w, RPID: "node.example"},
	} {
		env := sign(t, s, digest)
		signer, err := Verify(digest, env, ForRoot)
		if err != nil {
			t.Errorf("%s: %v", name, err)
		}
		if want, _ := AddressOf(signer.Key); signer.Agent != want {
			t.Errorf("%s: agent %s", name, signer.Agent.Hex())
		}
		if _, err := Verify(crypto.Keccak256Hash([]byte("another")), env, ForRoot); err == nil {
			t.Errorf("%s: a signature of another message was accepted", name)
		}
	}
}

// The root key signs every kind of transaction.
func TestRootSignsTransactions(t *testing.T) {
	k := newKeys(t)
	for _, tx := range []Transaction{
		call(k.agent, "setTopic(string)"),
		{Kind: KindJoin, Contract: "0xchat", Agent: k.agent, Nonce: "n", Body: `{"node":"n","nodeKey":"0x0000000000000000000000000000000000000001","sourceHash":"0x0000000000000000000000000000000000000000000000000000000000000002"}`},
		{Kind: KindLeave, Contract: "0xchat", Agent: k.agent, Nonce: "n", Body: `{}`, SourceHash: chatCode},
		{Kind: KindLeave, Contract: "0xchat", Agent: k.agent, Nonce: "n", Body: `{"member":"` + k.agent.Hex() + `"}`, SourceHash: chatCode}, // as older clients sent it
	} {
		stx, err := SignTx(tx, k.root)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := stx.Verify(); err != nil || stx.Grant() != nil {
			t.Errorf("%s by the root: %v", tx.Kind, err)
		}
	}
	// No one removes another member, even with the root key.
	removal, _ := SignTx(Transaction{Kind: KindLeave, Contract: "0xchat", Agent: k.agent, Nonce: "n",
		Body: `{"member":"0x0000000000000000000000000000000000000001"}`, SourceHash: chatCode}, k.root)
	if _, err := removal.Verify(); err == nil || !strings.Contains(err.Error(), "no one removes another") {
		t.Errorf("a removal: %v", err)
	}
	// Another key signing as the agent is refused.
	other, _ := NewP256Key()
	stx, _ := SignTx(call(k.agent, "post(string)"), P256Signer{Key: other})
	if _, err := stx.Verify(); err != ErrBadSignature {
		t.Errorf("another key: %v", err)
	}
}

// The node signs calls under a grant: only the functions it names.
func TestNodeGrant(t *testing.T) {
	k := newKeys(t)
	stx, err := SignTx(call(k.agent, "post(string)"), k.node)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := stx.Verify(); err != nil {
		t.Fatalf("node signs post: %v", err)
	}
	if g := stx.Grant(); g == nil || g.SourceHash != k.codeHash {
		t.Fatalf("grant = %v", g)
	}

	fail := func(name string, stx SignedTx, want string) {
		t.Helper()
		if _, err := stx.Verify(); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: %v, want %q", name, err, want)
		}
	}
	setTopic, _ := SignTx(call(k.agent, "setTopic(string)"), k.node)
	fail("a function the grant does not name", setTopic, "does not let the node call function")
	join, _ := SignTx(joinTx(k.agent, Address(k.nodeKey), k.codeHash), k.node)
	fail("a join under a call's grant", join, "not a join")

	otherNode, _ := crypto.GenerateKey()
	byOther, _ := SignTx(call(k.agent, "post(string)"), Secp256k1Signer{Key: otherNode, Cert: k.node.Cert})
	fail("another node with this grant", byOther, "not by the node the grant names")

	other := newKeys(t)
	forged, _ := CertifyGrant(Grant{Agent: k.agent, NodeKey: Address(k.nodeKey), SourceHash: k.codeHash,
		Kind: KindCall, Function: "transfer(address,uint256)", Nonce: "n"}, other.root)
	byForged, _ := SignTx(call(k.agent, "transfer(address,uint256)"), Secp256k1Signer{Key: k.nodeKey, Cert: forged})
	fail("a grant signed by another agent's root", byForged, "not signed by the agent's root key")

	changed := *k.node.Cert
	changed.Grant.Function = "transfer(address,uint256)"
	byChanged, _ := SignTx(call(k.agent, "transfer(address,uint256)"), Secp256k1Signer{Key: k.nodeKey, Cert: &changed})
	fail("a grant changed after signing", byChanged, "grant")

	empty, _ := CertifyGrant(Grant{Agent: k.agent, NodeKey: Address(k.nodeKey), SourceHash: k.codeHash, Kind: KindCall, Nonce: "n"}, k.root)
	byEmpty, _ := SignTx(call(k.agent, "post(string)"), Secp256k1Signer{Key: k.nodeKey, Cert: empty})
	fail("a call's grant with no function", byEmpty, "not a function signature")

	// A grant allows transactions only.
	if _, err := Verify(digest, sign(t, k.node, digest), ForQuery); err == nil {
		t.Error("a grant was accepted for a query")
	}
	if _, err := Verify(digest, sign(t, k.node, digest), ForRoot); err == nil {
		t.Error("a grant was accepted for a root signature")
	}
	if err := VerifyGrant(k.node.Cert); err != nil {
		t.Errorf("VerifyGrant: %v", err)
	}
}

// joinTx is a join of contract 0xchat that names this node and source.
func joinTx(agent, nodeKey ethcommon.Address, source ethcommon.Hash) Transaction {
	return Transaction{Kind: KindJoin, Contract: "0xchat", Agent: agent, Nonce: NewNonce(),
		Body: `{"node":"n","nodeKey":"` + nodeKey.Hex() + `","sourceHash":"` + source.Hex() + `"}`}
}

// deployTx is a deploy of source by this node.
func deployTx(agent, nodeKey ethcommon.Address, source Sources) Transaction {
	raw, _ := json.Marshal(source)
	return Transaction{Kind: KindDeploy, Agent: agent, Nonce: NewNonce(),
		Body: `{"node":"n","nodeKey":"` + nodeKey.Hex() + `","source":` + string(raw) +
			`,"compiler":{"version":"x"},"contract":"Chat","code":"0x00","abis":{"Chat":[]}}`}
}

// The node deploys the source and joins contracts of it under grants for them:
// only that source, and only naming itself.
func TestNodeDeployJoin(t *testing.T) {
	k := newKeys(t)
	source := Sources{"Chat.sol": "contract Chat {}"}
	k.codeHash = SourceHash(source)
	node := func(kind string) Secp256k1Signer { return Secp256k1Signer{Key: k.nodeKey, Cert: k.grant(t, kind, "")} }
	ok := func(name string, tx Transaction, s KeySigner) {
		t.Helper()
		stx, _ := SignTx(tx, s)
		if _, err := stx.Verify(); err != nil {
			t.Errorf("%s: %v", name, err)
		}
	}
	fail := func(name string, tx Transaction, s KeySigner, want string) {
		t.Helper()
		stx, _ := SignTx(tx, s)
		if _, err := stx.Verify(); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: %v, want %q", name, err, want)
		}
	}
	me := Address(k.nodeKey)
	ok("a deploy", deployTx(k.agent, me, source), node(KindDeploy))
	ok("a join", joinTx(k.agent, me, k.codeHash), node(KindJoin))
	fail("a deploy of another source", deployTx(k.agent, me, Sources{"Other.sol": "contract Other {}"}), node(KindDeploy), "another source")
	fail("a deploy naming another node", deployTx(k.agent, ethcommon.Address{9}, source), node(KindDeploy), "another node")
	fail("a join of another source", joinTx(k.agent, me, ethcommon.Hash{9}), node(KindJoin), "another source")
	fail("a join naming another node", joinTx(k.agent, ethcommon.Address{9}, k.codeHash), node(KindJoin), "another node")
	fail("a join under a deploy's grant", joinTx(k.agent, me, k.codeHash), node(KindDeploy), "not a join")
	fail("a call under a join's grant", call(k.agent, "post(string)"), node(KindJoin), "not a call")
	leave := Transaction{Kind: KindLeave, Contract: "0xchat", Agent: k.agent, Nonce: "n", Body: `{}`, SourceHash: chatCode}
	fail("a leave", leave, node(KindJoin), "not a leave")
}

func TestConsent(t *testing.T) {
	k := newKeys(t)
	appKey, _ := NewP256Key()
	c := Consent{Agent: k.agent, App: "https://wishes.example", AppKey: PublicKey(appKey), SourceHash: k.codeHash,
		Read: true, Functions: []string{"post(string)"}, Nonce: "n"}
	sc, err := SignConsent(c, k.root)
	if err != nil {
		t.Fatal(err)
	}
	if err := sc.Verify(); err != nil {
		t.Fatal(err)
	}
	byApp, _ := SignConsent(c, P256Signer{Key: appKey})
	if err := byApp.Verify(); err != ErrBadSignature {
		t.Errorf("consent signed by the app: %v", err)
	}
	sc.Consent.Functions = append(sc.Consent.Functions, "transfer(address,uint256)")
	if err := sc.Verify(); err == nil {
		t.Error("a changed consent was accepted")
	}
	every := Consent{Agent: k.agent, App: "https://node.example", AppKey: PublicKey(appKey), Read: true, Deploy: true, Nonce: "n"}
	if se, _ := SignConsent(every, k.root); se.Verify() == nil {
		t.Error("a consent for every contract that lets the app deploy")
	}
}

func TestWebAuthn(t *testing.T) {
	k := newKeys(t)
	fail := func(name string, env Envelope, want string) {
		t.Helper()
		if _, err := Verify(digest, env, ForRoot); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: %v, want %q", name, err, want)
		}
	}
	noUser := k.root
	noUser.Flags = 0x04 // verified, but not present
	fail("no user presence", sign(t, noUser, digest), "did not approve")

	env := sign(t, k.root, digest)
	env.ClientDataJSON = strings.Replace(env.ClientDataJSON, "webauthn.get", "webauthn.create", 1)
	fail("not an assertion", env, "not an assertion")

	fail("challenge of another message", sign(t, k.root, crypto.Keccak256Hash([]byte("other"))), "for another message")

	env = sign(t, k.root, digest)
	env.AuthenticatorData[33]++ // the signature counter
	fail("changed authenticator data", env, ErrBadSignature.Error())
}

// One signature over a Merkle tree of messages: each message checks with its
// own proof, and nothing else does.
func TestBatch(t *testing.T) {
	k := newKeys(t)
	for n := 1; n <= 9; n++ {
		digests := make([]ethcommon.Hash, n)
		for i := range digests {
			digests[i] = crypto.Keccak256Hash([]byte{byte(n), byte(i)})
		}
		envs, err := SignBatch(k.root, digests...)
		if err != nil {
			t.Fatal(err)
		}
		for i, d := range digests {
			if _, err := Verify(d, envs[i], ForRoot); err != nil {
				t.Errorf("%d messages, message %d: %v", n, i, err)
			}
			if n > 1 && len(envs[i].Proof) == 0 {
				t.Errorf("%d messages, message %d: no proof", n, i)
			}
		}
		if _, err := Verify(crypto.Keccak256Hash([]byte("other")), envs[0], ForRoot); err == nil {
			t.Errorf("%d messages: a message outside the tree was accepted", n)
		}
		if n > 1 {
			if _, err := Verify(digests[1], envs[0], ForRoot); err == nil {
				t.Errorf("%d messages: a message with another's proof was accepted", n)
			}
			changed := envs[0]
			changed.Proof = append([]ethcommon.Hash{}, envs[0].Proof...)
			changed.Proof[0][0]++
			if _, err := Verify(digests[0], changed, ForRoot); err == nil {
				t.Errorf("%d messages: a changed proof was accepted", n)
			}
		}
	}
	// A grant signed in a tree, with other messages: the node signs under it.
	g := Grant{Agent: k.agent, NodeKey: Address(k.nodeKey), SourceHash: k.codeHash, Kind: KindCall, Function: "like(uint256)", Nonce: NewNonce()}
	gh, _ := g.Hash()
	envs, _ := SignBatch(k.root, crypto.Keccak256Hash([]byte("consent")), gh, crypto.Keccak256Hash([]byte("another grant")))
	stx, _ := SignTx(call(k.agent, "like(uint256)"), Secp256k1Signer{Key: k.nodeKey, Cert: &Certificate{Grant: g, Signature: envs[1]}})
	if _, err := stx.Verify(); err != nil {
		t.Errorf("a call under a grant signed in a tree: %v", err)
	}
	long := envs[1]
	long.Proof = make([]ethcommon.Hash, maxProof+1)
	if _, err := Verify(gh, long, ForRoot); err == nil || !strings.Contains(err.Error(), "at most") {
		t.Errorf("a proof too long: %v", err)
	}
}

// Blocks carry signed transactions as their JSON text: it round-trips through
// RLP, so every partner computes the same block hash.
func TestSignedTxRLP(t *testing.T) {
	k := newKeys(t)
	for _, s := range []KeySigner{k.root, k.node} {
		stx, err := SignTx(Transaction{Contract: "0xchat", Kind: KindCall, Agent: k.agent, Nonce: "n",
			Body: `{"data":"` + hexutil.Encode(Selector("post(string)")) + `"}`, SourceHash: chatCode}, s)
		if err != nil {
			t.Fatal(err)
		}
		enc, err := rlp.EncodeToBytes([]SignedTx{stx})
		if err != nil {
			t.Fatal(err)
		}
		var dec []SignedTx
		if err := rlp.DecodeBytes(enc, &dec); err != nil {
			t.Fatal(err)
		}
		again, _ := rlp.EncodeToBytes(dec)
		if !bytes.Equal(enc, again) {
			t.Fatal("the encoding changed after a round trip")
		}
		if _, err := dec[0].Verify(); err != nil {
			t.Fatal(err)
		}
	}
}

// A registration signed by a real passkey in Chrome (captured by the browser
// test's tools): the node reads the browser's WebAuthn format.
func TestChromePasskey(t *testing.T) {
	raw, err := os.ReadFile("testdata/webauthn-chrome.json")
	if err != nil {
		t.Fatal(err)
	}
	var v struct {
		Registration Registration `json:"registration"`
		Digest       string       `json:"digest"`
		Signature    Envelope     `json:"signature"`
	}
	if err := json.Unmarshal(raw, &v); err != nil {
		t.Fatal(err)
	}
	if h, _ := v.Registration.Hash(); h.Hex() != v.Digest {
		t.Fatalf("digest %s, the browser signed %s", h.Hex(), v.Digest)
	}
	sr := SignedRegistration{Registration: v.Registration, Signature: v.Signature}
	if _, signer, err := sr.Verify(); err != nil || signer.Agent != v.Registration.Agent {
		t.Fatalf("chrome passkey: %v %v", signer, err)
	}
	sr.Registration.Nonce = "changed"
	if _, _, err := sr.Verify(); err == nil {
		t.Fatal("a changed registration was accepted")
	}
}
