package quota

import (
	"testing"

	"github.com/sonroyaalmerol/endmin-cli/internal/testkit/must"
)

func TestChoicesHoldOnlyWhatDiffersFromTheDefault(t *testing.T) {
	given := map[string]string{"zai": "work"}
	var c Choices
	c.Replace(given)
	given["zai"] = "changed"
	if got := c.For("zai"); got != "work" {
		t.Fatalf("zai = %q, want the choice at the time it was given", got)
	}
	must.Equal(t, c.Set("zai", "home"), "work")
	if old := c.Set("zai", ""); old != "home" || len(c.All()) != 0 {
		t.Fatalf("before = %q, all = %v; want home and nothing left", old, c.All())
	}
	var zero Choices
	if zero.Set("zai", "work"); zero.For("zai") != "work" {
		t.Fatal("the zero value keeps no choice")
	}
	zero.All()["zai"] = "changed"
	if zero.For("zai") != "work" {
		t.Fatal("a caller changed the choices through All")
	}
}
