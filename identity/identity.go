// Package identity holds ibc's signed objects and the one place where their
// signatures are checked (Verify, in envelope.go). An agent has two keys: its
// root key, on the user's device, which signs its registration, its grants
// and its transactions; and its node's key, which signs blocks, and signs
// transactions silently only under grants from the root, each naming the
// contract source and one call, deploy or join. Every message is signed as its EIP-712 digest, in
// an envelope that carries the key and the grant (see docs/keys.md).
package identity

import (
	"crypto/ecdsa"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"

	ethcommon "github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/common/hexutil"
	"github.com/ethereum/go-ethereum/crypto"
	"github.com/ethereum/go-ethereum/rlp"
	"github.com/ethereum/go-ethereum/signer/core/apitypes"
)

// The EIP-712 domain of every ibc signature.
const (
	DomainName    = "ibc"
	DomainVersion = "1"
)

// Transaction kinds.
const (
	KindDeploy    = "deploy"
	KindCall      = "call"
	KindJoin      = "join"
	KindLeave     = "leave"
	KindRotateKey = "rotate_key"
	// KindUpdateAddress changes the URL of the agent's node in a contract,
	// not its key: for a member or a guest.
	KindUpdateAddress = "update_address"
)

var (
	ErrBadSignature = errors.New("signature does not match the agent")
	ErrBadKind      = errors.New("unknown transaction kind")
)

// Transaction is something an agent wants to happen in a contract.
//
// Its digest (its id) is layered, so that the agent can later show one
// layer and keep the ones below it hidden: each layer is an EIP-712 struct
// that holds the hash of the layer below, and a salt, so that a hidden
// layer cannot be guessed (see docs/keys.md):
//
//	Transaction: agent, kind, nonce, agentPointers, contractPointers, contract
//	Contract:    salt, sourceHash, id, method
//	Method:      salt, selector, data
//	Data:        salt, body
//
// The pointers make every agent's transactions a DAG (the ssDA paper's
// personal ledger): each points to the agent's finalized transactions, and to
// the contract's, that no finalized transaction pointed to when it was signed.
type Transaction struct {
	Contract string            `json:"contract"` // contract id; empty for a deploy
	Kind     string            `json:"kind"`
	Agent    ethcommon.Address `json:"agent"`
	Nonce    string            `json:"nonce"`
	Body     string            `json:"body"` // JSON, by kind
	// AgentPointers and ContractPointers are the ids of finalized
	// transactions: the agent's own, in any contract, and the contract's.
	AgentPointers    []ethcommon.Hash `json:"agentPointers"`
	ContractPointers []ethcommon.Hash `json:"contractPointers"`
	// SourceHash is the contract's type: the SourceHash of its source.
	SourceHash ethcommon.Hash `json:"sourceHash"`
	// Selector is a call's function selector (0x and 8 hex digits, as the
	// call's data starts); empty for the other kinds.
	Selector string `json:"selector"`
	Salts    Salts  `json:"salts"`
}

// Salts are the random salts of a transaction's hidden layers.
type Salts struct {
	Contract ethcommon.Hash `json:"contract"`
	Method   ethcommon.Hash `json:"method"`
	Data     ethcommon.Hash `json:"data"`
}

// NewSalts returns random salts.
func NewSalts() Salts {
	var s Salts
	for _, h := range []*ethcommon.Hash{&s.Contract, &s.Method, &s.Data} {
		if _, err := rand.Read(h[:]); err != nil {
			panic(err)
		}
	}
	return s
}

// SignedTx is a transaction with its signature: by the agent's root key, or by its node under a grant.
type SignedTx struct {
	Tx        Transaction `json:"tx"`
	Signature Envelope    `json:"signature"`
}

// EncodeRLP writes the signed transaction into a block as its JSON text, so
// that blocks carry envelopes of any shape.
func (s SignedTx) EncodeRLP(w io.Writer) error {
	raw, err := json.Marshal(s)
	if err != nil {
		return err
	}
	return rlp.Encode(w, raw)
}

// DecodeRLP reads a signed transaction written by EncodeRLP.
func (s *SignedTx) DecodeRLP(st *rlp.Stream) error {
	raw, err := st.Bytes()
	if err != nil {
		return err
	}
	return json.Unmarshal(raw, s)
}

// Registration authorizes a node to act for an agent: to sign blocks of the
// agent's contracts with the node's key. The agent's root key signs it.
type Registration struct {
	Agent   ethcommon.Address `json:"agent"`
	Node    string            `json:"node"`    // the node's URL
	NodeKey ethcommon.Address `json:"nodeKey"` // the address of the node's key
	// The root passkey's credential id, so that the agent can be found from
	// its passkey on a new device; empty for other root keys.
	Credential hexutil.Bytes `json:"credential"`
	Nonce      string        `json:"nonce"`
}

// SignedRegistration is a registration with the root key's signature.
type SignedRegistration struct {
	Registration Registration `json:"registration"`
	Signature    Envelope     `json:"signature"`
}

var domainType = []apitypes.Type{{Name: "name", Type: "string"}, {Name: "version", Type: "string"}}

func domain() apitypes.TypedDataDomain {
	return apitypes.TypedDataDomain{Name: DomainName, Version: DomainVersion}
}

// The EIP-712 types of a transaction's layers.
var transactionTypes = apitypes.Types{
	"EIP712Domain": domainType,
	"Transaction": {
		{Name: "agent", Type: "address"},
		{Name: "kind", Type: "string"},
		{Name: "nonce", Type: "string"},
		{Name: "agentPointers", Type: "bytes32[]"},
		{Name: "contractPointers", Type: "bytes32[]"},
		{Name: "contract", Type: "Contract"},
	},
	"Contract": {
		{Name: "salt", Type: "bytes32"},
		{Name: "sourceHash", Type: "bytes32"},
		{Name: "id", Type: "string"},
		{Name: "method", Type: "Method"},
	},
	"Method": {
		{Name: "salt", Type: "bytes32"},
		{Name: "selector", Type: "string"},
		{Name: "data", Type: "Data"},
	},
	"Data": {
		{Name: "salt", Type: "bytes32"},
		{Name: "body", Type: "string"},
	},
}

func hashList(hs []ethcommon.Hash) []any {
	out := make([]any, len(hs))
	for i, h := range hs {
		out[i] = h.Hex()
	}
	return out
}

// TypedData returns the transaction as EIP-712 typed data: its layers, each
// a struct inside the one above.
func (t Transaction) TypedData() apitypes.TypedData {
	return apitypes.TypedData{
		Types:       transactionTypes,
		PrimaryType: "Transaction",
		Domain:      domain(),
		Message: apitypes.TypedDataMessage{
			"agent":            t.Agent.Hex(),
			"kind":             t.Kind,
			"nonce":            t.Nonce,
			"agentPointers":    hashList(t.AgentPointers),
			"contractPointers": hashList(t.ContractPointers),
			"contract": map[string]any{
				"salt":       t.Salts.Contract.Hex(),
				"sourceHash": t.SourceHash.Hex(),
				"id":         t.Contract,
				"method": map[string]any{
					"salt":     t.Salts.Method.Hex(),
					"selector": t.Selector,
					"data": map[string]any{
						"salt": t.Salts.Data.Hex(),
						"body": t.Body,
					},
				},
			},
		},
	}
}

// Hash returns the transaction's EIP-712 digest, which is its id.
func (t Transaction) Hash() (ethcommon.Hash, error) {
	return typedHash(t.TypedData())
}

// TypedData returns the registration as EIP-712 typed data.
func (r Registration) TypedData() apitypes.TypedData {
	return apitypes.TypedData{
		Types: apitypes.Types{
			"EIP712Domain": domainType,
			"Registration": {
				{Name: "agent", Type: "address"},
				{Name: "node", Type: "string"},
				{Name: "nodeKey", Type: "address"},
				{Name: "credential", Type: "bytes"},
				{Name: "nonce", Type: "string"},
			},
		},
		PrimaryType: "Registration",
		Domain:      domain(),
		Message: apitypes.TypedDataMessage{
			"agent":      r.Agent.Hex(),
			"node":       r.Node,
			"nodeKey":    r.NodeKey.Hex(),
			"credential": hexutil.Encode(r.Credential),
			"nonce":      r.Nonce,
		},
	}
}

// Hash returns the registration's EIP-712 digest.
func (r Registration) Hash() (ethcommon.Hash, error) {
	return typedHash(r.TypedData())
}

func typedHash(td apitypes.TypedData) (ethcommon.Hash, error) {
	digest, _, err := apitypes.TypedDataAndHash(td)
	if err != nil {
		return ethcommon.Hash{}, err
	}
	return ethcommon.BytesToHash(digest), nil
}

// Verify checks that the transaction is well formed and signed by its
// agent's root key, or by the agent's node under a grant, and returns its id.
// A node may sign only what its grant permits (Grant.Permits); execution
// then checks a call's grant against the contract. It uses
// no clock, so every partner reaches the same answer.
func (s SignedTx) Verify() (ethcommon.Hash, error) {
	if err := s.Tx.check(); err != nil {
		return ethcommon.Hash{}, err
	}
	hash, err := s.Tx.Hash()
	if err != nil {
		return ethcommon.Hash{}, err
	}
	signer, err := Verify(hash, s.Signature, ForTransaction)
	if err != nil {
		return ethcommon.Hash{}, err
	}
	if signer.Agent != s.Tx.Agent {
		return ethcommon.Hash{}, ErrBadSignature
	}
	if g := signer.Grant; g != nil {
		if err := g.Permits(s.Tx); err != nil {
			return ethcommon.Hash{}, err
		}
	}
	return hash, nil
}

// Grant returns the grant a node signed this transaction under, or nil if
// the agent's root key signed it. (Call it on a verified transaction.)
func (s SignedTx) Grant() *Grant {
	if s.Signature.Certificate == nil {
		return nil
	}
	return &s.Signature.Certificate.Grant
}

// Verify checks that the registration is signed by its agent's root key, and
// returns its digest and the root key.
func (s SignedRegistration) Verify() (ethcommon.Hash, Signer, error) {
	hash, err := s.Registration.Hash()
	if err != nil {
		return ethcommon.Hash{}, Signer{}, err
	}
	if s.Signature.Certificate != nil {
		return ethcommon.Hash{}, Signer{}, errors.New("a registration is signed by the root key")
	}
	signer, err := Verify(hash, s.Signature, ForRoot)
	if err != nil {
		return ethcommon.Hash{}, Signer{}, err
	}
	if signer.Agent != s.Registration.Agent {
		return ethcommon.Hash{}, Signer{}, ErrBadSignature
	}
	return hash, signer, nil
}

func (t Transaction) check() error {
	if t.Agent == (ethcommon.Address{}) {
		return errors.New("transaction has no agent")
	}
	switch t.Kind {
	case KindDeploy:
		if t.Contract != "" {
			return errors.New("a deploy has no contract")
		}
	case KindCall, KindJoin, KindLeave, KindRotateKey, KindUpdateAddress:
		if t.Contract == "" {
			return fmt.Errorf("a %s needs a contract", t.Kind)
		}
	default:
		return fmt.Errorf("%w %q", ErrBadKind, t.Kind)
	}
	body, err := t.ParseBody()
	if err != nil {
		return err
	}
	if b, ok := body.(*LeaveBody); ok && b.Member != (ethcommon.Address{}) && b.Member != t.Agent {
		return errors.New("an agent only leaves itself: no one removes another member")
	}
	return t.checkLayers(body)
}

// checkLayers checks what a transaction's layers repeat of its body: a call's
// selector, and the source hash of a deploy or a join. Partners check the
// rest against the contract (package execution).
func (t Transaction) checkLayers(body any) error {
	selector := ""
	if b, ok := body.(*CallBody); ok {
		selector = hexutil.Encode(b.Data[:4])
	}
	if t.Selector != selector {
		return fmt.Errorf("the transaction's selector %q is not its call's %q", t.Selector, selector)
	}
	switch b := body.(type) {
	case *DeployBody:
		if t.SourceHash != SourceHash(b.Source) {
			return errors.New("the transaction's source hash is not its deploy's")
		}
		if len(t.ContractPointers) > 0 {
			return errors.New("a deploy points to no transaction of its contract: it has none yet")
		}
	case *JoinBody:
		if t.SourceHash != b.SourceHash {
			return errors.New("the transaction's source hash is not its join's")
		}
	}
	if t.SourceHash == (ethcommon.Hash{}) {
		return errors.New("the transaction has no source hash")
	}
	return nil
}

// Fill sets what a transaction's layers can take from its body (a call's
// selector, a deploy's or a join's source hash) where it is unset, and
// random salts if it has none.
func (t *Transaction) Fill() {
	if t.Salts == (Salts{}) {
		t.Salts = NewSalts()
	}
	body, err := t.ParseBody()
	if err != nil {
		return
	}
	switch b := body.(type) {
	case *CallBody:
		if t.Selector == "" {
			t.Selector = hexutil.Encode(b.Data[:4])
		}
	case *DeployBody:
		if t.SourceHash == (ethcommon.Hash{}) {
			t.SourceHash = SourceHash(b.Source)
		}
	case *JoinBody:
		if t.SourceHash == (ethcommon.Hash{}) {
			t.SourceHash = b.SourceHash
		}
	}
}

// Bodies of the transaction kinds.
type (
	// A deploy creates an agreement: its root contract, from the source.
	DeployBody struct {
		Name     string `json:"name,omitempty"`
		Protocol string `json:"protocol,omitempty"`
		// ProtocolVersion is the version of the rules the contract runs by
		// (execution.ProtocolVersion); 0 (none): version 1.
		ProtocolVersion uint64            `json:"protocolVersion,omitempty"`
		DefaultApp      string            `json:"default_app,omitempty"`
		Profile         any               `json:"profile,omitempty"`
		Node            string            `json:"node"`
		NodeKey         ethcommon.Address `json:"nodeKey"`
		// The Solidity source, its files by path, and how the creator's node
		// compiled it (see package compiler). Partners join, and grant, by the
		// source's hash (SourceHash); a joining node compiles the source again
		// and checks Code, ABIs and Membership against it.
		Source   Sources         `json:"source"`
		Compiler json.RawMessage `json:"compiler"`
		// Contract is the root contract's name in the source ("Name" or
		// "path:Name"); Code is its creation bytecode (hex) and Args its
		// ABI-encoded constructor arguments, appended to Code at creation.
		Contract string        `json:"contract"`
		Code     string        `json:"code"`
		Args     hexutil.Bytes `json:"args,omitempty"`
		// ABIs is the ABI of every contract in the source, by name: what the
		// compiler made of it, for users' nodes to encode calls and decode
		// results. Execution does not read it.
		ABIs map[string]json.RawMessage `json:"abis"`
		// Membership lists the membership functions (MembershipFunctions)
		// the root contract defines: the agreement asks it to decide those
		// changes, and applies the defaults for the others.
		Membership []string `json:"membership,omitempty"`
	}
	// A call runs Data (calldata: a function's selector and its ABI-encoded
	// arguments) on the contract at To in the agreement's world; no To: the
	// root contract.
	CallBody struct {
		To   *ethcommon.Address `json:"to,omitempty"`
		Data hexutil.Bytes      `json:"data"`
	}
	JoinBody struct {
		Node    string            `json:"node"`
		NodeKey ethcommon.Address `json:"nodeKey"`
		Profile any               `json:"profile,omitempty"`
		// Guest joins as a guest partner: one that takes no part in
		// consensus, and whose node sends its transactions and reads to the
		// contract's hosts (its full partners). Host is the member whose
		// node the guest joined through; it keeps the guest informed.
		Guest bool              `json:"guest,omitempty"`
		Host  ethcommon.Address `json:"host,omitempty"`
		// SourceHash is the SourceHash of the contract's source as the
		// joining agent read it. Partners refuse the join if it is not the
		// contract's.
		SourceHash ethcommon.Hash `json:"sourceHash"`
	}
	// A leave is the agent's own: no one removes another, as no one adds
	// another. Member, if set (older clients sent it), must be the agent.
	LeaveBody struct {
		Member ethcommon.Address `json:"member,omitempty"`
	}
	RotateKeyBody struct {
		Node    string            `json:"node"` // the URL of the agent's new node
		NodeKey ethcommon.Address `json:"nodeKey"`
	}
	// An address update gives the agent's node in the contract a new URL.
	// It names no key: the node stays the same node.
	UpdateAddressBody struct {
		Node string `json:"node"`
	}
)

// ParseBody decodes the body for the transaction's kind. Numbers are kept
// as json.Number.
func (t Transaction) ParseBody() (any, error) {
	var body any
	switch t.Kind {
	case KindDeploy:
		body = &DeployBody{}
	case KindCall:
		body = &CallBody{}
	case KindJoin:
		body = &JoinBody{}
	case KindLeave:
		body = &LeaveBody{}
	case KindRotateKey:
		body = &RotateKeyBody{}
	case KindUpdateAddress:
		body = &UpdateAddressBody{}
	default:
		return nil, fmt.Errorf("%w %q", ErrBadKind, t.Kind)
	}
	dec := json.NewDecoder(strings.NewReader(t.Body))
	dec.UseNumber()
	if err := dec.Decode(body); err != nil {
		return nil, fmt.Errorf("%s body: %w", t.Kind, err)
	}
	switch b := body.(type) {
	case *DeployBody:
		if b.Code == "" || b.Contract == "" || b.NodeKey == (ethcommon.Address{}) {
			return nil, errors.New("deploy body needs contract, code and nodeKey")
		}
		if _, ok := b.ABIs[b.Contract]; !ok {
			return nil, fmt.Errorf("deploy body needs the abis of the source's contracts, %s's among them", b.Contract)
		}
		if err := checkMembership(b.Membership); err != nil {
			return nil, fmt.Errorf("deploy body: %w", err)
		}
		if len(b.Source) == 0 || len(b.Compiler) == 0 || string(b.Compiler) == "null" {
			return nil, errors.New("deploy body needs the source and the compiler that compiled it")
		}
		if err := b.Source.Validate(); err != nil {
			return nil, fmt.Errorf("deploy body: %w", err)
		}
	case *CallBody:
		if len(b.Data) < 4 {
			return nil, errors.New("call body needs data: a function's selector and its arguments")
		}
	case *JoinBody:
		if b.NodeKey == (ethcommon.Address{}) || b.Node == "" {
			return nil, errors.New("join body needs node and nodeKey")
		}
		if b.Guest && b.Host == (ethcommon.Address{}) {
			return nil, errors.New("a guest's join body needs its host")
		}
		if b.SourceHash == (ethcommon.Hash{}) {
			return nil, errors.New("join body needs the sourceHash of the contract's source")
		}
	case *RotateKeyBody:
		if b.NodeKey == (ethcommon.Address{}) || b.Node == "" {
			return nil, errors.New("rotate_key body needs node and nodeKey")
		}
	case *UpdateAddressBody:
		if b.Node == "" {
			return nil, errors.New("update_address body needs node")
		}
	}
	return body, nil
}

// NewNonce returns a random nonce.
func NewNonce() string {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		panic(err)
	}
	return hex.EncodeToString(b[:])
}

// SignHash signs a digest the way wallets do: 65 bytes, v = 27 or 28.
func SignHash(hash ethcommon.Hash, key *ecdsa.PrivateKey) ([]byte, error) {
	sig, err := crypto.Sign(hash[:], key)
	if err != nil {
		return nil, err
	}
	sig[64] += 27
	return sig, nil
}

// Recover returns the address that signed hash. It accepts v = 0/1 and 27/28.
func Recover(hash ethcommon.Hash, sig []byte) (ethcommon.Address, error) {
	if len(sig) != 65 {
		return ethcommon.Address{}, fmt.Errorf("signature must be 65 bytes, got %d", len(sig))
	}
	s := make([]byte, 65)
	copy(s, sig)
	if s[64] >= 27 {
		s[64] -= 27
	}
	if s[64] > 1 {
		return ethcommon.Address{}, errors.New("invalid signature recovery id")
	}
	pub, err := crypto.SigToPub(hash[:], s)
	if err != nil {
		return ethcommon.Address{}, err
	}
	return crypto.PubkeyToAddress(*pub), nil
}

// SignTx signs a transaction (the command line, the node under a grant, and
// tests; users sign in the browser). It fills the transaction first (Fill);
// the pointers and the source hash of a call, a leave, a key rotation or an
// address update are the caller's to set.
func SignTx(t Transaction, s KeySigner) (SignedTx, error) {
	t.Fill()
	hash, err := t.Hash()
	if err != nil {
		return SignedTx{}, err
	}
	env, err := s.SignDigest(hash)
	if err != nil {
		return SignedTx{}, err
	}
	return SignedTx{Tx: t, Signature: env}, nil
}

// SignRegistration signs a registration with a root key (the command line
// and tests).
func SignRegistration(r Registration, s KeySigner) (SignedRegistration, error) {
	hash, err := r.Hash()
	if err != nil {
		return SignedRegistration{}, err
	}
	env, err := s.SignDigest(hash)
	if err != nil {
		return SignedRegistration{}, err
	}
	return SignedRegistration{Registration: r, Signature: env}, nil
}

// Address returns the address of a secp256k1 key, such as a node key.
func Address(key *ecdsa.PrivateKey) ethcommon.Address {
	return crypto.PubkeyToAddress(key.PublicKey)
}

// LoadOrCreateNodeKey reads the node's key from path, creating it (readable
// by the owner only) if it does not exist.
func LoadOrCreateNodeKey(path string) (*ecdsa.PrivateKey, error) {
	key, err := crypto.LoadECDSA(path)
	if err == nil {
		return key, nil
	}
	if !errors.Is(err, os.ErrNotExist) {
		return nil, fmt.Errorf("node key %s: %w", path, err)
	}
	key, err = crypto.GenerateKey()
	if err != nil {
		return nil, err
	}
	if err := crypto.SaveECDSA(path, key); err != nil {
		return nil, fmt.Errorf("save node key %s: %w", path, err)
	}
	return key, nil
}

// CodeHash is the keccak256 of a contract's creation bytecode (hex, with or
// without 0x).
func CodeHash(code string) (ethcommon.Hash, error) {
	raw, err := hex.DecodeString(strings.TrimPrefix(strings.TrimSpace(code), "0x"))
	if err != nil || len(raw) == 0 {
		return ethcommon.Hash{}, errors.New("code must be hex bytecode")
	}
	return crypto.Keccak256Hash(raw), nil
}
