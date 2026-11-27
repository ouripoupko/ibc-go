package identity

import (
	"testing"

	ethcommon "github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/common/hexutil"
)

func TestValidSignature(t *testing.T) {
	for _, s := range []string{"post(string)", "f()", "pay(address,uint256)", "g((uint256,address)[],bytes32)", "_x$(uint8[2][])"} {
		if !ValidSignature(s) {
			t.Errorf("%s: invalid", s)
		}
	}
	for _, s := range []string{"post", "post()x", "post(string", "post(string))", "post (string)", "2f()", "f(uint256, address)", "f(Uint256)", ""} {
		if ValidSignature(s) {
			t.Errorf("%q: valid", s)
		}
	}
	// A grant names its function by signature, and only a call's grant names one.
	g := Grant{Agent: ethcommon.Address{1}, NodeKey: ethcommon.Address{2}, SourceHash: ethcommon.Hash{3}, Kind: KindCall, Function: "post"}
	if err := g.check(); err == nil {
		t.Error("a grant naming a function by name only")
	}
	g.Kind, g.Function = KindDeploy, "post(string)"
	if err := g.check(); err == nil {
		t.Error("a deploy grant naming a function")
	}
	g.Kind, g.Function = KindRotateKey, ""
	if err := g.check(); err == nil {
		t.Error("a grant for a key rotation")
	}
}

func TestSelector(t *testing.T) {
	if hexutil.Encode(Selector("transfer(address,uint256)")) != "0xa9059cbb" {
		t.Fatal("selector of transfer(address,uint256)")
	}
}
