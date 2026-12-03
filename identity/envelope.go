package identity

import (
	"bytes"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"math/big"
	"slices"

	ethcommon "github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/common/hexutil"
	"github.com/ethereum/go-ethereum/crypto"
	"github.com/ethereum/go-ethereum/signer/core/apitypes"
)

// Signature schemes: how a key signs a message's EIP-712 digest.
const (
	// SchemeSecp256k1 is an Ethereum key: a 65-byte secp256k1 signature of
	// the digest (as wallets and key files make it). The public key is
	// recovered from the signature.
	SchemeSecp256k1 = "secp256k1-eip712"
	// SchemeP256 is a P-256 key, as WebCrypto keeps it: ECDSA with SHA-256
	// over the digest, the signature as r and s (64 bytes).
	SchemeP256 = "p256"
	// SchemeWebAuthn is a passkey: the digest is the WebAuthn challenge, and
	// the signature (DER) covers the authenticator data and the hash of the
	// client data, as WebAuthn defines.
	SchemeWebAuthn = "webauthn"
)

// Envelope is a signature with everything needed to check it: the scheme,
// the public key, and, for the agent's node signing silently, the grant
// that allows it. A partner can check a transaction from its envelope alone.
type Envelope struct {
	Scheme string        `json:"scheme"`
	Key    hexutil.Bytes `json:"key,omitempty"` // uncompressed public key, 65 bytes (optional for secp256k1)
	Sig    hexutil.Bytes `json:"sig"`
	// WebAuthn only.
	AuthenticatorData hexutil.Bytes `json:"authenticatorData,omitempty"`
	ClientDataJSON    string        `json:"clientDataJSON,omitempty"`
	// When the agent's node signs a transaction silently: the root's grant.
	Certificate *Certificate `json:"certificate,omitempty"`
	// For one signature over several messages: the message's Merkle proof.
	// The key signed the root of a Merkle tree whose leaves are the
	// messages' digests (see MerkleRoot); empty: it signed the digest itself.
	Proof []ethcommon.Hash `json:"proof,omitempty"`
}

// Grant lets the agent's node sign one kind of transaction for the agent,
// silently, for contracts of one source: calls to one function, deploys, or
// joins. The agent's root key signs it; partners check every node-signed
// transaction against it.
type Grant struct {
	Agent      ethcommon.Address `json:"agent"`
	NodeKey    ethcommon.Address `json:"nodeKey"`    // the node that may sign
	SourceHash ethcommon.Hash    `json:"sourceHash"` // SourceHash of the contract's Solidity source
	Kind       string            `json:"kind"`       // KindCall, KindDeploy, KindJoin or KindLeave
	Function   string            `json:"function"`   // for a call: the function, by signature, "pay(address,uint256)"; else empty
	Nonce      string            `json:"nonce"`
}

// Certificate is a grant with the root key's signature.
type Certificate struct {
	Grant     Grant    `json:"grant"`
	Signature Envelope `json:"signature"`
}

// Signer is who signed, as Verify found it.
type Signer struct {
	Agent ethcommon.Address // the key's address, or, for a node signing under a grant, the agent
	Key   []byte            // the public key that signed
	Grant *Grant            // the grant a node signed under, or nil
}

// Purposes: what a signature is for.
type Purpose int

const (
	// ForRoot: registrations, consents and grants: the agent's root key only.
	ForRoot Purpose = iota
	// ForTransaction: the root key, or the agent's node under a grant.
	ForTransaction
	// ForQuery: any key; the node decides whose it is (the root, or an app).
	ForQuery
)

// Verify checks that env is a signature of digest by its key, and, if it
// carries a grant, that the agent's root signed the grant for this key (only
// for transactions). It is the only place where signatures are checked, and
// it uses no clock: every partner reaches the same answer.
func Verify(digest ethcommon.Hash, env Envelope, purpose Purpose) (Signer, error) {
	if len(env.Proof) > maxProof {
		return Signer{}, fmt.Errorf("a Merkle proof has at most %d hashes", maxProof)
	}
	key, err := checkScheme(MerkleRoot(digest, env.Proof), env)
	if err != nil {
		return Signer{}, err
	}
	addr, err := AddressOf(key)
	if err != nil {
		return Signer{}, err
	}
	if env.Certificate == nil {
		return Signer{Agent: addr, Key: key}, nil
	}

	if purpose != ForTransaction {
		return Signer{}, errors.New("a grant only allows a node to sign transactions")
	}
	g := env.Certificate.Grant
	if err := g.check(); err != nil {
		return Signer{}, err
	}
	if addr != g.NodeKey {
		return Signer{}, errors.New("signature: not by the node the grant names")
	}
	if env.Certificate.Signature.Certificate != nil {
		return Signer{}, errors.New("grant: signed under another grant")
	}
	gh, err := g.Hash()
	if err != nil {
		return Signer{}, err
	}
	issuer, err := Verify(gh, env.Certificate.Signature, ForRoot)
	if err != nil {
		return Signer{}, fmt.Errorf("grant: %w", err)
	}
	if issuer.Agent != g.Agent {
		return Signer{}, errors.New("grant: not signed by the agent's root key")
	}
	return Signer{Agent: g.Agent, Key: key, Grant: &g}, nil
}

// VerifyGrant checks a grant on its own: its fields, and that the agent's
// root key signed it.
func VerifyGrant(c *Certificate) error {
	if err := c.Grant.check(); err != nil {
		return err
	}
	h, err := c.Grant.Hash()
	if err != nil {
		return err
	}
	if c.Signature.Certificate != nil {
		return errors.New("grant: signed under another grant")
	}
	issuer, err := Verify(h, c.Signature, ForRoot)
	if err != nil {
		return fmt.Errorf("grant: %w", err)
	}
	if issuer.Agent != c.Grant.Agent {
		return errors.New("grant: not signed by the agent's root key")
	}
	return nil
}

func (g Grant) check() error {
	if g.Agent == (ethcommon.Address{}) || g.NodeKey == (ethcommon.Address{}) || g.SourceHash == (ethcommon.Hash{}) {
		return errors.New("a grant names an agent, a node and a source hash")
	}
	switch g.Kind {
	case KindCall:
		if !ValidSignature(g.Function) {
			return fmt.Errorf("grant: %q is not a function signature, such as pay(address,uint256)", g.Function)
		}
	case KindDeploy, KindJoin, KindLeave:
		if g.Function != "" {
			return fmt.Errorf("a grant for a %s names no function", g.Kind)
		}
	default:
		return fmt.Errorf("a grant is for a call, a deploy, a join or a leave, not %q", g.Kind)
	}
	return nil
}

// Permits checks that the grant lets its node sign this transaction: of the
// grant's kind; a call to the grant's function; a deploy of the grant's
// source, or a join that names it, by the grant's node. Execution checks
// the rest against the contract: that a call's or a leave's contract is of
// the grant's source, and that the node is still the agent's node there.
func (g Grant) Permits(t Transaction) error {
	if t.Kind != g.Kind {
		return fmt.Errorf("the grant lets the node sign a %s, not a %s: it needs the root key", g.Kind, t.Kind)
	}
	if t.SourceHash != g.SourceHash {
		return errors.New("the grant is for another source than the transaction's")
	}
	body, err := t.ParseBody()
	if err != nil {
		return err
	}
	switch b := body.(type) {
	case *CallBody:
		if !bytes.Equal(Selector(g.Function), b.Data[:4]) {
			return fmt.Errorf("the grant does not let the node call function %s: it needs the root key", hexutil.Encode(b.Data[:4]))
		}
	case *DeployBody:
		if SourceHash(b.Source) != g.SourceHash {
			return errors.New("the grant is for another source than the deploy's")
		}
		if b.NodeKey != g.NodeKey {
			return errors.New("the deploy names another node than the grant's")
		}
	case *JoinBody:
		if b.SourceHash != g.SourceHash {
			return errors.New("the grant is for another source than the join's")
		}
		if b.NodeKey != g.NodeKey {
			return errors.New("the join names another node than the grant's")
		}
		// A leave names no source: partners check the grant against the
		// contract, as for a call.
	}
	return nil
}

// checkScheme verifies the signature of signed by the envelope's key, and
// returns that key.
func checkScheme(signed ethcommon.Hash, env Envelope) ([]byte, error) {
	switch env.Scheme {
	case SchemeSecp256k1:
		if len(env.Sig) != 65 {
			return nil, errors.New("a secp256k1 signature is 65 bytes")
		}
		pub, err := recoverPub(signed, env.Sig)
		if err != nil {
			return nil, err
		}
		key := crypto.FromECDSAPub(pub)
		if len(env.Key) > 0 && !bytes.Equal(env.Key, key) {
			return nil, ErrBadSignature
		}
		return key, nil

	case SchemeP256:
		pub, err := p256Key(env.Key)
		if err != nil {
			return nil, err
		}
		if len(env.Sig) != 64 {
			return nil, errors.New("a p256 signature is 64 bytes (r and s)")
		}
		h := sha256.Sum256(signed[:])
		r, s := new(big.Int).SetBytes(env.Sig[:32]), new(big.Int).SetBytes(env.Sig[32:])
		if !ecdsa.Verify(pub, h[:], r, s) {
			return nil, ErrBadSignature
		}
		return env.Key, nil

	case SchemeWebAuthn:
		pub, err := p256Key(env.Key)
		if err != nil {
			return nil, err
		}
		if err := checkWebAuthn(signed, env, pub); err != nil {
			return nil, err
		}
		return env.Key, nil
	}
	return nil, fmt.Errorf("unknown signature scheme %q", env.Scheme)
}

// checkWebAuthn verifies a passkey's assertion: the client data's type and
// challenge, the user-presence flag, and the signature.
func checkWebAuthn(signed ethcommon.Hash, env Envelope, pub *ecdsa.PublicKey) error {
	ad := env.AuthenticatorData
	if len(ad) < 37 {
		return errors.New("webauthn: authenticator data too short")
	}
	const userPresent = 0x01
	if ad[32]&userPresent == 0 {
		return errors.New("webauthn: the user did not approve")
	}
	var cd struct {
		Type      string `json:"type"`
		Challenge string `json:"challenge"`
	}
	if err := json.Unmarshal([]byte(env.ClientDataJSON), &cd); err != nil {
		return fmt.Errorf("webauthn client data: %w", err)
	}
	if cd.Type != "webauthn.get" {
		return errors.New("webauthn: not an assertion")
	}
	if cd.Challenge != base64.RawURLEncoding.EncodeToString(signed[:]) {
		return errors.New("webauthn: the signature is for another message")
	}
	cdHash := sha256.Sum256([]byte(env.ClientDataJSON))
	h := sha256.Sum256(append(slices.Clone([]byte(ad)), cdHash[:]...))
	if !ecdsa.VerifyASN1(pub, h[:], env.Sig) {
		return ErrBadSignature
	}
	return nil
}

func p256Key(key []byte) (*ecdsa.PublicKey, error) {
	pub, err := ecdsa.ParseUncompressedPublicKey(elliptic.P256(), key)
	if err != nil {
		return nil, fmt.Errorf("p256 key: %w", err)
	}
	return pub, nil
}

func recoverPub(hash ethcommon.Hash, sig []byte) (*ecdsa.PublicKey, error) {
	s := slices.Clone(sig)
	if s[64] >= 27 {
		s[64] -= 27
	}
	if s[64] > 1 {
		return nil, errors.New("invalid signature recovery id")
	}
	return crypto.SigToPub(hash[:], s)
}

// AddressOf returns the agent address of a public key: the last 20 bytes of
// the keccak256 of its coordinates, Ethereum's formula, for secp256k1 and
// P-256 keys alike.
func AddressOf(key []byte) (ethcommon.Address, error) {
	if len(key) != 65 || key[0] != 4 {
		return ethcommon.Address{}, errors.New("a public key is 65 bytes, uncompressed")
	}
	return ethcommon.BytesToAddress(crypto.Keccak256(key[1:])[12:]), nil
}

// PublicKey returns a key's public key, uncompressed (65 bytes).
func PublicKey(key *ecdsa.PrivateKey) []byte {
	return elliptic.Marshal(key.Curve, key.X, key.Y) //nolint:staticcheck // the uncompressed form, for both curves
}

// TypedData returns the grant as EIP-712 typed data.
func (g Grant) TypedData() apitypes.TypedData {
	return apitypes.TypedData{
		Types: apitypes.Types{
			"EIP712Domain": domainType,
			"Grant": {
				{Name: "agent", Type: "address"},
				{Name: "nodeKey", Type: "address"},
				{Name: "sourceHash", Type: "bytes32"},
				{Name: "kind", Type: "string"},
				{Name: "function", Type: "string"},
				{Name: "nonce", Type: "string"},
			},
		},
		PrimaryType: "Grant",
		Domain:      domain(),
		Message: apitypes.TypedDataMessage{
			"agent":      g.Agent.Hex(),
			"nodeKey":    g.NodeKey.Hex(),
			"sourceHash": g.SourceHash.Hex(),
			"kind":       g.Kind,
			"function":   g.Function,
			"nonce":      g.Nonce,
		},
	}
}

// Hash returns the grant's EIP-712 digest.
func (g Grant) Hash() (ethcommon.Hash, error) {
	return typedHash(g.TypedData())
}

func stringList(items []string) []any {
	out := make([]any, len(items))
	for i, s := range items {
		out[i] = s
	}
	return out
}
