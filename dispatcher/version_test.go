package dispatcher

import (
	"os"
	"regexp"
	"strconv"
	"testing"
)

// The JavaScript client, whose approval page the node serves, speaks the
// node's versions.
func TestAPIVersionMatchesClient(t *testing.T) {
	src, err := os.ReadFile("../js/src/ibc.ts")
	if err != nil {
		t.Fatal(err)
	}
	for name, want := range map[string]int{"API_VERSION": APIVersion, "MIN_API_VERSION": MinAPIVersion} {
		m := regexp.MustCompile(`export const ` + name + ` = (\d+);`).FindSubmatch(src)
		if m == nil {
			t.Fatalf("js/src/ibc.ts has no %s", name)
		}
		if got, _ := strconv.Atoi(string(m[1])); got != want {
			t.Errorf("js/src/ibc.ts %s = %d; the node's is %d", name, got, want)
		}
	}
	if MinAPIVersion > APIVersion {
		t.Errorf("MinAPIVersion %d is above APIVersion %d", MinAPIVersion, APIVersion)
	}
}
