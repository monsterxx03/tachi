//go:build !headless

package main

// The launcher's calculator: a query that is arithmetic gets an answer row above the app matches.
//
// Why it lives here rather than in the page: the box already hands every keystroke to List (there is
// no debounce — see useFilterInput), so evaluating there costs no extra round trip, and the desktop
// module is the side of this app that HAS tests. The whole evaluator is a pure function over a
// string, so launcher_calc_test.go can pin the grammar without a window.
//
// What it deliberately does NOT do: `%`. A launcher's percent is «15% of what» — `100-20%` meaning
// 80 is a rule calculators get wrong more often than right, and `10 % 3` is rarer here than the
// trap. Writing 0.15 always means one thing, so the percent key is simply not part of the grammar.
//
// A query that does not parse is not an error to report — it is a search. Only an expression that
// DID parse and still cannot be computed (division by zero, overflow) earns a row of its own, so the
// panel never swallows something the reader typed without saying why.

import (
	"fmt"
	"math"
	"strconv"
	"strings"
)

// The two kinds of row this file can put in the list. They are plain strings on the wire (the page
// switches on them), and the empty kind means "an application" — see LauncherItem.Kind.
const (
	launcherKindCalc      = "calc"       // Name is the result; Enter/click copies it
	launcherKindCalcError = "calc-error" // Name is the sentence; nothing to copy
)

// calcMaxInput is a sanity bound on what gets parsed: an expression this long is not someone doing
// arithmetic in a launcher, and parsing it is not the thing to spend a keystroke's budget on.
const calcMaxInput = 256

// calcAnswer is what a parsed expression produced: exactly one of the two is set.
type calcAnswer struct {
	// Value is the result, already formatted for display AND for the clipboard (they are the same
	// string on purpose — a number that reads one way and pastes another is a second source of truth).
	Value string
	// Err is a plain sentence for an expression that parsed but cannot be computed.
	Err string
}

// launcherCalcRow decides whether a query is arithmetic and, if so, what row the panel should show
// above the apps. ok=false means "not arithmetic": the query goes on being an application search.
func launcherCalcRow(query string) (LauncherItem, bool) {
	answer, ok := calcQuery(query)
	if !ok {
		return LauncherItem{}, false
	}
	if answer.Err != "" {
		return LauncherItem{Kind: launcherKindCalcError, Name: answer.Err, Detail: "换个写法试试"}, true
	}
	return LauncherItem{Kind: launcherKindCalc, Name: answer.Value, Detail: "⏎ 复制"}, true
}

// calcQuery parses and evaluates a launcher query as arithmetic.
//
// Two things make something arithmetic here, and the second is what keeps the launcher honest:
//   - it parses completely (a half-typed `1+` is a search, not a syntax error), and
//   - it contains a binary operator, or the reader forced it with a leading `=`.
//
// The operator requirement is why typing `42` still searches for an app called 42 (and why the box
// can keep offering the rest of the typed word): a result row that appears for every digit would
// make the list jump while someone types a name.
func calcQuery(query string) (calcAnswer, bool) {
	if len(query) > calcMaxInput {
		return calcAnswer{}, false
	}
	src := normalizeCalc(query)
	forced := false
	if strings.HasPrefix(src, "=") {
		forced = true
		src = src[1:]
	}
	if strings.TrimSpace(src) == "" {
		return calcAnswer{}, false
	}
	p := &calcParser{src: src}
	value, err := p.parse()
	if err != nil || !p.done() {
		return calcAnswer{}, false
	}
	// A lone number, or a lone unary sign, stays a search unless the reader said `=`.
	if !forced && !p.sawBinary {
		return calcAnswer{}, false
	}
	if msg := valueError(value); msg != "" {
		return calcAnswer{Err: msg}, true
	}
	return calcAnswer{Value: formatCalc(value)}, true
}

// normalizeCalc maps the characters an IME (or a numeric keypad) actually produces onto the ones the
// grammar knows. Spaces are dropped here rather than in the parser: `1 000` is ambiguous (two numbers
// with no operator), and dropping them keeps `3 + 4` readable without a rule about whitespace.
func normalizeCalc(query string) string {
	r := strings.NewReplacer(
		"×", "*", "÷", "/", "−", "-", "–", "-",
		"＋", "+", "－", "-", "＊", "*", "／", "/",
		"（", "(", "）", ")", "　", " ",
		" ", "", "\t", "",
	)
	return r.Replace(strings.TrimSpace(query))
}

// valueError turns a non-finite result into the sentence the row shows. It is checked on the result
// rather than at each division because `1/(2-2)` reaches the same place through a compound
// expression, and a checker at the `/` would have to walk back up to say why.
func valueError(v float64) string {
	switch {
	case math.IsInf(v, 0), math.IsNaN(v):
		return "不能除以 0"
	case math.Abs(v) > 1e15, v != 0 && math.Abs(v) < 1e-9:
		return "结果太大或太小"
	}
	return ""
}

// formatCalc prints a result the reader can paste straight into code: no thousands separators (what
// is shown IS what is copied), no trailing zeros, and 12 significant digits — enough that
// `0.1+0.2` prints 0.3 instead of the float's own noise, and few enough that a division does not
// print seventeen meaningless digits.
func formatCalc(v float64) string {
	return strconv.FormatFloat(v, 'g', 12, 64)
}

// calcParser is a textbook recursive-descent parser over the expression string. Precedence, loosest
// first: `+ -`, then `* /`, then unary `+ -`, then `^` (right-associative), then numbers and
// parentheses. Unary sits above `^` so `-2^2` is -(2^2) = -4, which is what a minus in front of a
// power has always meant.
type calcParser struct {
	src string
	pos int
	// sawBinary records that at least one operator had a left operand — the difference between
	// `1+2` (arithmetic) and `12` (a search for an app called 12).
	sawBinary bool
}

func (p *calcParser) done() bool { return p.pos >= len(p.src) }

func (p *calcParser) peek() byte {
	if p.done() {
		return 0
	}
	return p.src[p.pos]
}

func (p *calcParser) parse() (float64, error) {
	v, err := p.expr()
	if err != nil {
		return 0, err
	}
	if !p.done() {
		return 0, fmt.Errorf("unexpected %q", p.src[p.pos:])
	}
	return v, nil
}

func (p *calcParser) expr() (float64, error) {
	left, err := p.term()
	if err != nil {
		return 0, err
	}
	for {
		switch p.peek() {
		case '+', '-':
			op := p.peek()
			p.pos++
			p.sawBinary = true
			right, err := p.term()
			if err != nil {
				return 0, err
			}
			if op == '+' {
				left += right
			} else {
				left -= right
			}
		default:
			return left, nil
		}
	}
}

func (p *calcParser) term() (float64, error) {
	left, err := p.unary()
	if err != nil {
		return 0, err
	}
	for {
		switch p.peek() {
		case '*', '/':
			op := p.peek()
			p.pos++
			p.sawBinary = true
			right, err := p.unary()
			if err != nil {
				return 0, err
			}
			if op == '*' {
				left *= right
			} else {
				// Division is left alone here: a zero divisor is not a parse failure, and the row
				// that says so is built from the RESULT (see valueError), not from this branch.
				left /= right
			}
		default:
			return left, nil
		}
	}
}

func (p *calcParser) unary() (float64, error) {
	switch p.peek() {
	case '-':
		p.pos++
		v, err := p.unary()
		return -v, err
	case '+':
		p.pos++
		return p.unary()
	}
	return p.power()
}

func (p *calcParser) power() (float64, error) {
	base, err := p.primary()
	if err != nil {
		return 0, err
	}
	if p.peek() != '^' {
		return base, nil
	}
	p.pos++
	p.sawBinary = true
	exp, err := p.unary() // right-associative: 2^3^2 is 2^(3^2)
	if err != nil {
		return 0, err
	}
	return math.Pow(base, exp), nil
}

func (p *calcParser) primary() (float64, error) {
	if p.peek() == '(' {
		p.pos++
		v, err := p.expr()
		if err != nil {
			return 0, err
		}
		if p.peek() != ')' {
			return 0, fmt.Errorf("missing )")
		}
		p.pos++
		return v, nil
	}
	start := p.pos
	for !p.done() {
		c := p.src[p.pos]
		if (c < '0' || c > '9') && c != '.' {
			break
		}
		p.pos++
	}
	if p.pos == start {
		return 0, fmt.Errorf("expected a number")
	}
	return strconv.ParseFloat(p.src[start:p.pos], 64)
}
