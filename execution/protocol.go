package execution

import (
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
)

// A contract's protocol version fixes how its partners' nodes run it: how
// its records are executed (EVM fork, gas, block context) and the format of
// the messages its nodes exchange. Its deploy names it (KeyProtocolVersion;
// none: version 1), and every partner runs the contract at that version, so
// they compute the same states. A node runs the versions from
// MinProtocolVersion to ProtocolVersion; it refuses to deploy, join or apply
// a contract of another version (docs/architecture.md, "Versions").
//
// Version 1 is the rules every contract had before versions were named. It
// is frozen: a change that would make any partner compute another result,
// or that older nodes would not understand, is a new version.
const (
	ProtocolVersion    uint64 = 1
	MinProtocolVersion uint64 = 1
)

// KeyProtocolVersion is the deploy's field, and so the contract document's,
// that names the contract's protocol version.
const KeyProtocolVersion = "protocolVersion"

// ErrUnsupportedProtocol is returned for a contract whose protocol version
// this node does not run. It is not a contract's outcome: the node stops
// applying the contract until it is upgraded.
var ErrUnsupportedProtocol = errors.New("unsupported protocol version")

// SupportsProtocol reports whether this node runs contracts of version v.
func SupportsProtocol(v uint64) bool {
	return MinProtocolVersion <= v && v <= ProtocolVersion
}

// UnsupportedProtocol is the error for a contract of version v.
func UnsupportedProtocol(v uint64) error {
	return fmt.Errorf("%w: the contract runs protocol version %d, this node runs %s; upgrade the node",
		ErrUnsupportedProtocol, v, ProtocolRange())
}

// ProtocolRange describes the versions this node runs, for messages.
func ProtocolRange() string {
	if MinProtocolVersion == ProtocolVersion {
		return fmt.Sprintf("version %d", ProtocolVersion)
	}
	return fmt.Sprintf("versions %d to %d", MinProtocolVersion, ProtocolVersion)
}

// ProtocolVersionOf reads the protocol version of a deploy's fields, or of
// a contract document: none is version 1.
func ProtocolVersionOf(fields map[string]any) (uint64, error) {
	v, ok := fields[KeyProtocolVersion]
	if !ok || v == nil {
		return 1, nil
	}
	var n uint64
	var err error
	switch x := v.(type) {
	case json.Number:
		n, err = strconv.ParseUint(x.String(), 10, 64)
	case float64:
		n = uint64(x)
		if float64(n) != x {
			err = errors.New("not an integer")
		}
	case uint64:
		n = x
	case int:
		n, err = uint64(x), nil
		if x < 0 {
			err = errors.New("negative")
		}
	default:
		err = fmt.Errorf("a %T", v)
	}
	if err == nil && n == 0 {
		err = errors.New("zero")
	}
	if err != nil {
		return 0, fmt.Errorf("invalid %s %v: %v", KeyProtocolVersion, v, err)
	}
	return n, nil
}

// checkProtocol returns an error unless this node runs the contract whose
// document (or deploy) has these fields.
func checkProtocol(fields map[string]any) error {
	v, err := ProtocolVersionOf(fields)
	if err != nil {
		return fmt.Errorf("%w: %v", ErrUnsupportedProtocol, err)
	}
	if !SupportsProtocol(v) {
		return UnsupportedProtocol(v)
	}
	return nil
}

// ProtocolVersion returns the protocol version of agent's copy of a
// contract (a partner's or a guest's), and whether the agent has one.
func (n *Navigator) ProtocolVersion(agent, contract string) (uint64, bool, error) {
	doc := n.contracts(agent).Document(contract)
	exists, err := doc.Exists()
	if err != nil || !exists {
		return 0, false, err
	}
	fields, err := doc.Fields()
	if err != nil {
		return 0, false, err
	}
	v, err := ProtocolVersionOf(fields)
	return v, err == nil, err
}
