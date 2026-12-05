package main

import "testing"

// TestCalcQuery pins the grammar and, just as important, the boundary between "arithmetic" and
// "an application search": the rows that fall in between are where this feature can annoy someone.
func TestCalcQuery(t *testing.T) {
	cases := []struct {
		query string
		value string
		err   string
		ok    bool
	}{
		// Arithmetic.
		{query: "1+2", value: "3", ok: true},
		{query: "12 * 3", value: "36", ok: true},
		{query: "12×3", value: "36", ok: true},
		{query: "10/4", value: "2.5", ok: true},
		{query: "10÷4", value: "2.5", ok: true},
		{query: "(2+3)*4", value: "20", ok: true},
		{query: "2^10", value: "1024", ok: true},
		{query: "2^3^2", value: "512", ok: true}, // right-associative
		{query: "-2^2", value: "-4", ok: true},   // the minus is outside the power
		{query: "3+-4", value: "-1", ok: true},   // unary in an operand position
		{query: "5 - −3", value: "8", ok: true},  // the IME's minus sign
		{query: "0007+0", value: "7", ok: true},
		{query: "0.1+0.2", value: "0.3", ok: true}, // the float's noise, not the float
		{query: "1/8", value: "0.125", ok: true},

		// Forced with `=`, which also allows an expression with no operator.
		{query: "=3", value: "3", ok: true},
		{query: "=-3", value: "-3", ok: true},

		// Parsed but not computable: a row, with a sentence instead of a number.
		{query: "1/0", err: "不能除以 0", ok: true},
		{query: "1/(2-2)", err: "不能除以 0", ok: true},

		// NOT arithmetic: a search. A bare number, a lone sign, a half-typed expression, a
		// percent (deliberately not in the grammar — see launcher_calc.go), and anything with a
		// character the grammar does not know.
		{query: ""},
		{query: "42"},
		{query: "-3"},
		{query: "1+"},
		{query: "(1+2"},
		{query: "42-"},
		{query: "3 4"},
		{query: "1..2"},
		{query: "200*15%"},
		{query: "calc"},
		{query: "safari 2+2"},
		{query: "2+2=4"},
	}
	for _, c := range cases {
		answer, ok := calcQuery(c.query)
		if ok != c.ok {
			t.Errorf("%q: ok = %v, want %v (%+v)", c.query, ok, c.ok, answer)
			continue
		}
		if !ok {
			continue
		}
		if answer.Value != c.value || answer.Err != c.err {
			t.Errorf("%q: got value %q err %q, want value %q err %q",
				c.query, answer.Value, answer.Err, c.value, c.err)
		}
	}
}

// TestLauncherCalcRowIsARowNotAnApp pins what the panel is handed: a calc row carries no Path (it
// launches nothing), and the error row is a different Kind — the page copies the first and does
// nothing with the second.
func TestLauncherCalcRowIsARowNotAnApp(t *testing.T) {
	row, ok := launcherCalcRow("6*7")
	if !ok || row.Kind != launcherKindCalc || row.Name != "42" || row.Path != "" {
		t.Fatalf("6*7: got %+v ok=%v", row, ok)
	}
	row, ok = launcherCalcRow("6/0")
	if !ok || row.Kind != launcherKindCalcError || row.Name != "不能除以 0" || row.Path != "" {
		t.Fatalf("6/0: got %+v ok=%v", row, ok)
	}
	if _, ok := launcherCalcRow("chrome"); ok {
		t.Fatal("an app name must not become a calc row")
	}
}
