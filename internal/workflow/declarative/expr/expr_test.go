package expr

import (
	"errors"
	"strings"
	"testing"
)

func TestEvalLegacyExpressions(t *testing.T) {
	tests := []struct {
		name string
		src  string
		vars map[string]string
		want bool
	}{
		{name: "bare equal matches", src: "outcome == done", vars: map[string]string{"outcome": "done"}, want: true},
		{name: "bare equal differs", src: "outcome == done", vars: map[string]string{"outcome": "blocked"}, want: false},
		{name: "single quoted equal", src: "outcome == 'done'", vars: map[string]string{"outcome": "done"}, want: true},
		{name: "bare not equal differs", src: "outcome != blocked", vars: map[string]string{"outcome": "blocked"}, want: false},
		{name: "bare not equal matches", src: "outcome != blocked", vars: map[string]string{"outcome": "done"}, want: true},
		{name: "bare in matches", src: "outcome in [done, blocked]", vars: map[string]string{"outcome": "done"}, want: true},
		{name: "bare in differs", src: "outcome in [done, blocked]", vars: map[string]string{"outcome": "other"}, want: false},
		{name: "in empty list", src: "outcome in []", vars: map[string]string{"outcome": "done"}, want: false},
		{name: "dotted key in matches", src: `report.md in ["ok"]`, vars: map[string]string{"report.md": "ok"}, want: true},
		{name: "dotted key in differs", src: `report.md in ["ok"]`, vars: map[string]string{"report.md": "no"}, want: false},
		{name: "dotted key not empty", src: `report.md != ""`, vars: map[string]string{"report.md": "ok"}, want: true},
		{name: "dotted key empty", src: `report.md != ""`, vars: map[string]string{"report.md": ""}, want: false},
		{name: "declared simple key", src: `analysis == "ok"`, vars: map[string]string{"analysis": "ok"}, want: true},
		{name: "digit leading bare value", src: "outcome == 2fa-required", vars: map[string]string{"outcome": "2fa-required"}, want: true},
		{name: "digit leading bare value in list", src: "outcome in [3rd-party, done]", vars: map[string]string{"outcome": "3rd-party"}, want: true},
		{name: "numeric bare equal matches", src: "report == 200", vars: map[string]string{"report": "200"}, want: true},
		{name: "numeric bare equal differs", src: "report == 200", vars: map[string]string{"report": "404"}, want: false},
		{name: "numeric bare value in list matches", src: "report in [200, 404]", vars: map[string]string{"report": "404"}, want: true},
		{name: "boolean bare equal matches", src: "report == true", vars: map[string]string{"report": "true"}, want: true},
		{name: "boolean bare equal differs", src: "report == true", vars: map[string]string{"report": "false"}, want: false},
		{name: "boolean bare not equal matches", src: "report != false", vars: map[string]string{"report": "true"}, want: true},
		{name: "boolean bare not equal differs", src: "report != false", vars: map[string]string{"report": "false"}, want: false},
		{name: "declared bare value matches", src: "report == other", vars: map[string]string{"report": "other", "other": "different"}, want: true},
		{name: "declared bare value differs", src: "report == other", vars: map[string]string{"report": "different", "other": "different"}, want: false},
		{name: "outcome bare value matches", src: "report == outcome", vars: map[string]string{"report": "outcome", "outcome": "done"}, want: true},
		{name: "numeric boolean declared bare values in list match", src: "report in [200, true, other]", vars: map[string]string{"report": "other", "other": "x"}, want: true},
		{name: "numeric boolean declared bare values in list differ", src: "report in [200, true, other]", vars: map[string]string{"report": "false", "other": "x"}, want: false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := Eval(tt.src, tt.vars)
			if err != nil {
				t.Fatalf("Eval(%q) error = %v; want result %v", tt.src, err, tt.want)
			}
			if got != tt.want {
				t.Fatalf("Eval(%q) = %v; want %v", tt.src, got, tt.want)
			}
		})
	}
}

func TestEvalCELExpressions(t *testing.T) {
	tests := []struct {
		name string
		src  string
		vars map[string]string
		want bool
	}{
		{name: "and matches", src: `outcome == "done" && status == "ok"`, vars: map[string]string{"outcome": "done", "status": "ok"}, want: true},
		{name: "and differs", src: `outcome == "done" && status == "ok"`, vars: map[string]string{"outcome": "done", "status": "warn"}, want: false},
		{name: "or matches", src: `outcome == "done" || status == "warn"`, vars: map[string]string{"outcome": "blocked", "status": "warn"}, want: true},
		{name: "negation", src: `!(outcome == "blocked")`, vars: map[string]string{"outcome": "done"}, want: true},
		{name: "size equals", src: `size(outcome) == 4`, vars: map[string]string{"outcome": "done"}, want: true},
		{name: "startsWith", src: `outcome.startsWith("do")`, vars: map[string]string{"outcome": "done"}, want: true},
		{name: "contains", src: `outcome.contains("on")`, vars: map[string]string{"outcome": "done"}, want: true},
		{name: "comprehension", src: `["a", "b"].exists(x, x == outcome)`, vars: map[string]string{"outcome": "b"}, want: true},
		{name: "comprehension bound variable on right", src: `["a", "b"].exists(x, outcome == x)`, vars: map[string]string{"outcome": "b"}, want: true},
		{name: "comprehension bound variable on right with legacy value", src: `outcome != blocked && ["a", "b"].exists(x, outcome == x)`, vars: map[string]string{"outcome": "b"}, want: true},
		{name: "comprehension selection equal", src: `[{"name": "b"}].exists(x, outcome == x.name)`, vars: map[string]string{"outcome": "b"}, want: true},
		{name: "comprehension selection not equal", src: `[{"name": "b"}].exists(x, outcome != x.name)`, vars: map[string]string{"outcome": "b"}, want: false},
		{name: "comprehension selection in list", src: `[{"name": "b"}].exists(x, outcome in [x.name])`, vars: map[string]string{"outcome": "b"}, want: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := Eval(tt.src, tt.vars)
			if err != nil {
				t.Fatalf("Eval(%q) error = %v; want result %v", tt.src, err, tt.want)
			}
			if got != tt.want {
				t.Fatalf("Eval(%q) = %v; want %v", tt.src, got, tt.want)
			}
		})
	}
}

func TestEvalDottedKeysLeaveMethodCallsIntact(t *testing.T) {
	tests := []struct {
		name string
		src  string
		vars map[string]string
		want bool
	}{
		{name: "simple key method call", src: `report.startsWith("ok") && report.md != ""`, vars: map[string]string{"report": "ok", "report.md": "x"}, want: true},
		{name: "dotted key method call", src: `report.md.startsWith("ok")`, vars: map[string]string{"report.md": "ok.md"}, want: true},
		{name: "hyphen key comparison", src: `build-id != "failed"`, vars: map[string]string{"build-id": "passed"}, want: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := Eval(tt.src, tt.vars)
			if err != nil {
				t.Fatalf("Eval(%q) error = %v; want result %v", tt.src, err, tt.want)
			}
			if got != tt.want {
				t.Fatalf("Eval(%q) = %v; want %v", tt.src, got, tt.want)
			}
		})
	}
}

func TestEvalMapSelectionsOnRightHandSide(t *testing.T) {
	tests := []struct {
		name string
		src  string
		vars map[string]string
		want bool
	}{
		{name: "equal matches", src: `outcome == vars.status`, vars: map[string]string{"outcome": "ok", "status": "ok"}, want: true},
		{name: "equal differs", src: `outcome == vars.status`, vars: map[string]string{"outcome": "ok", "status": "bad"}, want: false},
		{name: "not equal differs", src: `outcome != vars.status`, vars: map[string]string{"outcome": "ok", "status": "bad"}, want: true},
		{name: "not equal matches", src: `outcome != vars.status`, vars: map[string]string{"outcome": "ok", "status": "ok"}, want: false},
		{name: "in matches", src: `outcome in [vars.status]`, vars: map[string]string{"outcome": "ok", "status": "ok"}, want: true},
		{name: "in differs", src: `outcome in [vars.status]`, vars: map[string]string{"outcome": "ok", "status": "bad"}, want: false},
		{name: "alongside legacy value", src: `outcome == vars.status && outcome != blocked`, vars: map[string]string{"outcome": "ok", "status": "ok"}, want: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := Eval(tt.src, tt.vars)
			if err != nil {
				t.Fatalf("Eval(%q) error = %v; want result %v", tt.src, err, tt.want)
			}
			if got != tt.want {
				t.Fatalf("Eval(%q) = %v; want %v", tt.src, got, tt.want)
			}
		})
	}
}

func TestEvalKeepsNumericOperands(t *testing.T) {
	tests := []struct {
		name string
		src  string
		vars map[string]string
		want bool
	}{
		{name: "subtraction matches", src: `size(outcome) == 5-1`, vars: map[string]string{"outcome": "done"}, want: true},
		{name: "subtraction differs", src: `size(outcome) == 5-2`, vars: map[string]string{"outcome": "done"}, want: false},
		{name: "spaced subtraction", src: `size(outcome) == 5 - 1`, vars: map[string]string{"outcome": "done"}, want: true},
		{name: "hex literal", src: `size(outcome) == 0x4`, vars: map[string]string{"outcome": "done"}, want: true},
		{name: "unsigned literal", src: `uint(size(outcome)) == 4u`, vars: map[string]string{"outcome": "done"}, want: true},
		{name: "float exponent", src: `double(size(outcome)) == 4.0e0`, vars: map[string]string{"outcome": "done"}, want: true},
		{name: "float positive exponent", src: `double(size(outcome)) == 4.0e+0`, vars: map[string]string{"outcome": "done"}, want: true},
		{name: "bound variable subtraction", src: `[5].exists(x, size(outcome) == x-1)`, vars: map[string]string{"outcome": "done"}, want: true},
		{name: "bound variable subtraction differs", src: `[5].exists(x, size(outcome) == x-1)`, vars: map[string]string{"outcome": "don"}, want: false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := Eval(tt.src, tt.vars)
			if err != nil {
				t.Fatalf("Eval(%q) error = %v; want result %v", tt.src, err, tt.want)
			}
			if got != tt.want {
				t.Fatalf("Eval(%q) = %v; want %v", tt.src, got, tt.want)
			}
		})
	}
}

func TestValidateAcceptsDeclaredDottedAndHyphenatedKeys(t *testing.T) {
	declared := map[string]bool{"report.md": true, "build-id": true, "analysis": true}
	tests := []struct {
		name string
		src  string
	}{
		{name: "dotted key comparison", src: `report.md in ["ok"]`},
		{name: "dotted key method call", src: `report.md.startsWith("ok")`},
		{name: "hyphen key comparison", src: `build-id != ""`},
		{name: "simple key method call", src: `analysis.contains("o")`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if err := Validate(tt.src, declared); err != nil {
				t.Fatalf("Validate(%q) error = %v; want nil", tt.src, err)
			}
		})
	}
}

func TestValidateRejectsUndeclaredKey(t *testing.T) {
	err := Validate(`missing == "done"`, map[string]bool{})
	if !errors.Is(err, errUndeclaredKey) {
		t.Fatalf("Validate error = %v; want undeclared key error", err)
	}
}

func TestEvalRejectsMissingOutcome(t *testing.T) {
	_, err := Eval(`outcome != blocked`, map[string]string{})
	if !errors.Is(err, errUnknownKey) {
		t.Fatalf("Eval error = %v; want unknown key error", err)
	}
}

func TestEvalAllowsOutcomeFreeExpression(t *testing.T) {
	got, err := Eval(`["a"].exists(x, x == "a")`, map[string]string{})
	if err != nil {
		t.Fatalf("Eval error = %v; want true", err)
	}
	if !got {
		t.Fatal("Eval = false; want true")
	}
}

func TestEvalRejectsMissingKey(t *testing.T) {
	_, err := Eval(`analysis == "ok"`, map[string]string{"outcome": "done"})
	if !errors.Is(err, errUnknownKey) {
		t.Fatalf("Eval error = %v; want unknown key error", err)
	}
}

func TestEvalRejectsMissingMapKey(t *testing.T) {
	_, err := Eval(`vars["analysis"] == "ok"`, map[string]string{"outcome": "done"})
	if !errors.Is(err, errUnknownKey) {
		t.Fatalf("Eval error = %v; want unknown key error", err)
	}
}

func TestValidateRejectsNonBooleanExpression(t *testing.T) {
	for _, src := range []string{"outcome", "size(outcome)"} {
		err := Validate(src, map[string]bool{})
		if !errors.Is(err, errNonBoolean) {
			t.Fatalf("Validate(%q) error = %v; want non-boolean error", src, err)
		}
	}
}

func TestValidateRejectsShellCharacters(t *testing.T) {
	expressions := []string{
		`outcome == "done"; ls`,
		"outcome == `ls`",
		`outcome == $HOME`,
		`outcome == "a\b"`,
		"outcome == \"done\"\n",
		"outcome == \"done\"\r",
	}
	for _, src := range expressions {
		err := Validate(src, map[string]bool{})
		if !errors.Is(err, errDisallowed) {
			t.Fatalf("Validate(%q) error = %v; want disallowed characters error", src, err)
		}
	}
}

func TestValidateRejectsEmptyExpression(t *testing.T) {
	err := Validate("  \t ", map[string]bool{})
	if !errors.Is(err, errEmpty) {
		t.Fatalf("Validate error = %v; want empty expression error", err)
	}
}

func TestValidateRejectsUndeclaredFunction(t *testing.T) {
	err := Validate(`outcome == lower("done")`, map[string]bool{})
	if err == nil {
		t.Fatal("Validate(lower) error = nil; want undeclared function error")
	}
}

func TestEvalEnforcesCostLimit(t *testing.T) {
	src := "[" + strings.Repeat("1,", 20000) + "1].exists(x, x == 0)"
	_, err := Eval(src, map[string]string{"outcome": "done"})
	if !errors.Is(err, errCostLimit) {
		t.Fatalf("Eval error = %v; want cost limit error", err)
	}
}
