package common

import (
	"encoding/json"
	"errors"
	"testing"

	ethcommon "github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/core/rawdb"
	"github.com/ethereum/go-ethereum/core/vm"
	"github.com/ethereum/go-ethereum/crypto"
)

// newCoin deploys testdata/Coin.sol with a sink that collects every record's
// logs, by ledger index.
func newCoin(t *testing.T) (*State, testContract, map[uint64][]Log) {
	t.Helper()
	coin := readContract(t, "Coin")
	doc := NewMemoryDocument(map[string]any{
		KeyPID:  creator,
		KeyCode: coin.code,
		KeyArgs: coin.args(t, "Coin.sol:Coin", map[string]any{"supply": json.Number("1000")}),
	})
	kept := map[uint64][]Log{}
	s := NewState(doc, NewMemoryCollection(), rawdb.NewMemoryDatabase())
	s.SetLogSink(func(index uint64, logs []Log) error {
		kept[index] = logs
		return nil
	})
	if err := s.Run(creator, t0); err != nil {
		t.Fatalf("Run: %v", err)
	}
	return s, coin, kept
}

func TestLogsOfSucceededRecordsOnly(t *testing.T) {
	s, coin, kept := newCoin(t)
	alice, bob := AgentAddress(creator), AgentAddress("bob")
	transfer := crypto.Keccak256Hash([]byte("Transfer(address,address,uint256)"))

	// The constructor's mint is the deploy's log, at index 1.
	if l := kept[1]; len(l) != 1 || l[0].Address != s.Address() || len(l[0].Topics) != 3 ||
		l[0].Topics[0] != transfer || l[0].Topics[1] != (ethcommon.Hash{}) || l[0].Topics[2] != ethcommon.BytesToHash(alice.Bytes()) {
		t.Fatalf("deploy logs = %+v", kept[1])
	}
	if _, err := s.Call(creator, nil, coin.encode(t, "transfer", map[string]any{"to": bob.Hex(), "amount": "300"}), t1); err != nil {
		t.Fatal(err)
	}
	// Emits, then reverts: no log.
	if _, err := s.Call(creator, nil, coin.encode(t, "transfer", map[string]any{"to": bob.Hex(), "amount": "5000"}), t1); !errors.Is(err, vm.ErrExecutionReverted) {
		t.Fatalf("overdraft: %v", err)
	}
	if _, err := s.Call(creator, nil, coin.encode(t, "note", map[string]any{"tag": "rent", "text": "for May"}), t1); err != nil {
		t.Fatal(err)
	}
	// A read emits nothing that is kept.
	if _, err := s.View("bob", nil, coin.encode(t, "transfer", map[string]any{"to": alice.Hex(), "amount": "0"}), t1); err != nil {
		t.Fatal(err)
	}
	if len(kept) != 3 || len(kept[2]) != 1 || kept[3] != nil || len(kept[4]) != 1 {
		t.Fatalf("kept logs at %v", kept)
	}

	got := coin.abis.DecodeLog(kept[2][0])
	if got.Event != "Transfer" || got.Signature != "Transfer(address,address,uint256)" ||
		got.Args["from"] != alice.Hex() || got.Args["to"] != bob.Hex() || got.Args["amount"] != "300" {
		t.Fatalf("decoded transfer = %+v", got)
	}
	got = coin.abis.DecodeLog(kept[4][0])
	if got.Event != "Note" || got.Args["text"] != "for May" ||
		got.Args["tag"] != crypto.Keccak256Hash([]byte("rent")).Hex() { // an indexed string is its hash
		t.Fatalf("decoded note = %+v", got)
	}
	// A log the source does not declare stays as it is.
	other := Log{Address: s.Address(), Topics: []ethcommon.Hash{{1}}, Data: []byte{1}}
	if got := coin.abis.DecodeLog(other); got.Event != "" || got.Args != nil {
		t.Fatalf("undeclared log decoded: %+v", got)
	}
	if topic, ok := coin.abis.Event("Transfer"); !ok || topic != transfer {
		t.Fatalf("Event(Transfer) = %s, %v", topic, ok)
	}
	if _, ok := coin.abis.Event("Missing"); ok {
		t.Fatal("Event(Missing) found")
	}
}

func TestLedgerKeepsLogs(t *testing.T) {
	l := NewBlockChain(rawdb.NewMemoryDatabase(), "alice").Contract("c")
	for _, i := range []uint64{1, 3, 7} {
		if err := l.PutLogs(i, []Log{{Topics: []ethcommon.Hash{{byte(i)}}, Data: []byte{}}}); err != nil {
			t.Fatal(err)
		}
	}
	// Writing a record's logs again replaces them.
	if err := l.PutLogs(3, []Log{{Topics: []ethcommon.Hash{{3}}, Data: []byte{}}}); err != nil {
		t.Fatal(err)
	}
	var got []uint64
	if err := l.Logs(2, func(index uint64, logs []Log) error {
		if len(logs) != 1 || logs[0].Topics[0] != (ethcommon.Hash{byte(index)}) {
			t.Errorf("logs at %d = %+v", index, logs)
		}
		got = append(got, index)
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 || got[0] != 3 || got[1] != 7 {
		t.Fatalf("indexes from 2 = %v, want [3 7]", got)
	}
	// Records and logs share the ledger's key range without mixing.
	if n, _ := l.Len(); n != 0 {
		t.Fatalf("ledger length %d after keeping logs", n)
	}
}
