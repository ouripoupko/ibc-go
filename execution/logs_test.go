package execution

import (
	"encoding/json"
	"fmt"
	"os"
	"strings"
	"testing"

	ethcommon "github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/common/hexutil"
	"github.com/ethereum/go-ethereum/core/rawdb"
	"github.com/ethereum/go-ethereum/crypto"

	"github.com/ouripoupko/ibc-go/common"
)

func coinABIs(t *testing.T) *common.ABISet {
	t.Helper()
	raw, err := os.ReadFile("../testdata/Coin.abi")
	if err != nil {
		t.Fatal(err)
	}
	set, err := common.NewABISet(map[string]json.RawMessage{"Coin.sol:Coin": raw})
	if err != nil {
		t.Fatal(err)
	}
	return set
}

// coinRecord is a call of the Coin's method by alice, at ledger index.
func coinRecord(t *testing.T, index uint64, method, values string) Record {
	return indexed(record(t, fmt.Sprintf(`{"type":"POST","action":"contract_write","contract":%q,
		"agent":%q,"data":%q,"message":{},"timestamp":"20240102030500000000","hash_code":"h"}`,
		contract, alice, hexutil.Encode(encode(t, coinABIs(t), method, values)))), index)
}

func TestNavigatorKeepsLogs(t *testing.T) {
	db := rawdb.NewMemoryDatabase()
	out := newRecordingOutput()
	n := newNavigator(t, db, out)

	mustSubmit(t, n, registerRecord(t, "reg"))
	deploy := deployRecord(t, `{}`)
	bin, err := os.ReadFile("../testdata/Coin.bin")
	if err != nil {
		t.Fatal(err)
	}
	deploy.Message.Fields[common.KeyCode] = "0x" + strings.TrimSpace(string(bin))
	deploy.Message.Fields[common.KeyArgs] = constructorArgs(t, "../testdata/Coin.abi", `{"supply": 1000}`)
	mustSubmit(t, n, deploy)
	bob := common.AgentAddress(bob).Hex()
	mustSubmit(t, n, coinRecord(t, 2, "transfer", fmt.Sprintf(`{"to":%q,"amount":300}`, bob)))
	mustSubmit(t, n, coinRecord(t, 3, "transfer", fmt.Sprintf(`{"to":%q,"amount":5000}`, bob))) // refused
	mustSubmit(t, n, coinRecord(t, 4, "note", `{"tag":"rent","text":"May"}`))
	replies := out.wait(t, 5)

	// The stream's replies carry the logs of the records that succeeded.
	if len(replies[1].Logs) != 1 || len(replies[2].Logs) != 1 || replies[3].Error == "" || replies[3].Logs != nil || len(replies[4].Logs) != 1 {
		t.Fatalf("replies' logs: %+v", replies)
	}

	page, err := n.Logs(alice, contract, 0, 0, LogFilter{})
	if err != nil {
		t.Fatal(err)
	}
	if len(page.Logs) != 3 || page.Next != 5 || page.More || page.LogsFrom != 1 {
		t.Fatalf("page = %+v", page)
	}
	for i, want := range []uint64{1, 2, 4} {
		e := page.Logs[i]
		if e.Index != want || e.Position != 0 || e.Agent != alice || e.Timestamp == "" || e.Tx == "" {
			t.Fatalf("log %d = %+v", i, e)
		}
	}
	if page.Logs[0].Tx != contract || page.Logs[1].Tx != "h2" {
		t.Fatalf("txs %s, %s", page.Logs[0].Tx, page.Logs[1].Tx)
	}

	// Payments to bob: the Transfer topic, any sender, bob as receiver.
	transfer := crypto.Keccak256Hash([]byte("Transfer(address,address,uint256)"))
	toBob := LogFilter{Topics: [][]ethcommon.Hash{{transfer}, nil, {ethcommon.BytesToHash(ethcommon.HexToAddress(bob).Bytes())}}}
	if page, err := n.Logs(alice, contract, 0, 0, toBob); err != nil || len(page.Logs) != 1 || page.Logs[0].Index != 2 {
		t.Fatalf("payments to bob = %+v, %v", page, err)
	}
	// Another contract's address matches nothing.
	if page, err := n.Logs(alice, contract, 0, 0, LogFilter{Addresses: []ethcommon.Address{{1}}}); err != nil || len(page.Logs) != 0 {
		t.Fatalf("other address = %+v, %v", page, err)
	}

	// Pages of one log.
	var got []uint64
	from := uint64(0)
	for range 5 {
		page, err := n.Logs(alice, contract, from, 1, LogFilter{})
		if err != nil {
			t.Fatal(err)
		}
		for _, e := range page.Logs {
			got = append(got, e.Index)
		}
		from = page.Next
		if !page.More {
			break
		}
	}
	if fmt.Sprint(got) != "[1 2 4]" || from != 5 {
		t.Fatalf("paged %v, next %d", got, from)
	}
	// Asking from beyond the applied records: nothing yet, ask again from there.
	if page, err := n.Logs(alice, contract, 9, 0, LogFilter{}); err != nil || len(page.Logs) != 0 || page.Next != 9 || page.More {
		t.Fatalf("from 9 = %+v, %v", page, err)
	}
	if _, err := n.Logs(alice, "nope", 0, 0, LogFilter{}); err == nil {
		t.Fatal("logs of an unknown contract")
	}

	// A contract this node applied before it kept logs: they start at the
	// next record it applies.
	if err := contractDoc(db).Update(map[string]any{KeyLogsFrom: nil}); err != nil {
		t.Fatal(err)
	}
	n.Close()
	n2 := newNavigator(t, db, out) // a restarted node
	mustSubmit(t, n2, coinRecord(t, 5, "note", `{"tag":"x","text":"y"}`))
	out.wait(t, 6)
	if page, err := n2.Logs(alice, contract, 0, 0, LogFilter{}); err != nil || page.LogsFrom != 5 || len(page.Logs) != 4 {
		t.Fatalf("after the upgrade: %+v, %v", page, err)
	}
}
