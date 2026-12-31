package pluginhost

import (
	"errors"
	"math"
	"strconv"
	"strings"
)

type parser struct{ s string }

func calculate(s string) (string, error) {
	if len(s) > 1024 {
		return "", errors.New("表达式过长")
	}
	x := parser{strings.ToLower(s)}
	v, ok := x.expr(0, 0)
	if !ok || strings.TrimSpace(x.s) != "" {
		return "", errors.New("表达式无效或结果超出范围")
	}
	return strconv.FormatFloat(v, 'g', -1, 64), nil
}
func (x *parser) peek() byte {
	x.s = strings.TrimLeft(x.s, " \t\n\r")
	if len(x.s) == 0 {
		return 0
	}
	return x.s[0]
}
func finite(v float64) bool { return !math.IsInf(v, 0) && !math.IsNaN(v) }
func (x *parser) expr(minPrec, depth int) (float64, bool) {
	if depth > 64 {
		return 0, false
	}
	left, ok := x.atom(depth)
	if !ok || !finite(left) {
		return 0, false
	}
	for {
		op := x.peek()
		prec := map[byte]int{'+': 1, '-': 1, '*': 2, '/': 2, '^': 3, '%': 4}[op]
		if prec == 0 || prec < minPrec {
			return left, true
		}
		x.s = x.s[1:]
		if op == '%' {
			left /= 100
			continue
		}
		next := prec + 1
		if op == '^' {
			next = prec
		}
		right, ok := x.expr(next, depth+1)
		if !ok {
			return 0, false
		}
		switch op {
		case '+':
			left += right
		case '-':
			left -= right
		case '*':
			left *= right
		case '/':
			if right == 0 {
				return 0, false
			}
			left /= right
		case '^':
			left = math.Pow(left, right)
		}
		if !finite(left) {
			return 0, false
		}
	}
}
func (x *parser) atom(depth int) (float64, bool) {
	c := x.peek()
	if c == '+' || c == '-' {
		x.s = x.s[1:]
		v, ok := x.expr(3, depth+1)
		if c == '-' {
			v = -v
		}
		return v, ok
	}
	i := 0
	for i < len(x.s) && x.s[i] >= 'a' && x.s[i] <= 'z' {
		i++
	}
	if i > 0 || c == '(' {
		name := x.s[:i]
		x.s = x.s[i:]
		if name == "pi" {
			return math.Pi, true
		}
		if name == "e" {
			return math.E, true
		}
		if x.peek() != '(' {
			return 0, false
		}
		x.s = x.s[1:]
		v, ok := x.expr(0, depth+1)
		if !ok || x.peek() != ')' {
			return 0, false
		}
		x.s = x.s[1:]
		if name == "" {
			return v, true
		}
		fn := map[string]func(float64) float64{"sqrt": math.Sqrt, "sin": math.Sin, "cos": math.Cos, "tan": math.Tan, "abs": math.Abs, "ln": math.Log, "log": math.Log10, "round": math.Round, "floor": math.Floor, "ceil": math.Ceil, "exp": math.Exp}[name]
		if fn == nil {
			return 0, false
		}
		return fn(v), true
	}
	for i < len(x.s) && strings.ContainsRune("0123456789.", rune(x.s[i])) {
		i++
	}
	if i < len(x.s) && x.s[i] == 'e' {
		i++
		if i < len(x.s) && (x.s[i] == '+' || x.s[i] == '-') {
			i++
		}
		for i < len(x.s) && x.s[i] >= '0' && x.s[i] <= '9' {
			i++
		}
	}
	v, err := strconv.ParseFloat(x.s[:i], 64)
	x.s = x.s[i:]
	return v, err == nil
}
