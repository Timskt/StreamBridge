package automation

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"math/big"
	"strings"
	"time"
	"unicode/utf8"
)

// Scripts are pure projections from an event to a bounded scalar object.
// ParseExpr supplies syntax only. Compilation discards the AST and accepts
// only the operations below. No Go code, imports or reflection are executed.
const (
	scriptMaxBytes      = 2048
	scriptMaxFields     = 8
	scriptMaxOperations = 64
	scriptMaxDepth      = 10
	scriptMaxReads      = 8
	scriptMaxText       = 1024
	scriptNumberBits    = 512
)

var (
	errScriptOperand = errors.New("参数类型不匹配")
	errScriptNumber  = errors.New("数值超出精度范围")
	errScriptText    = errors.New("字符串超过 1024 字节")
	errScriptBudget  = errors.New("脚本超过执行预算")
)

type scriptExpression func(*scriptScope) (any, error)
type workflowScript []scriptAssignment
type scriptAssignment struct {
	line     int
	field    string
	evaluate scriptExpression
}

type scriptScope struct {
	event    json.RawMessage
	now      time.Time
	deadline time.Time
	fields   map[string]any
}

type scriptCompiler struct {
	names      map[string]bool
	operations int
	reads      int
}

func compileWorkflowScript(source string) (workflowScript, error) {
	if len(source) > scriptMaxBytes || !utf8.ValidString(source) {
		return nil, errors.New("脚本需要 UTF-8，最多 2048 字节")
	}
	c := scriptCompiler{names: make(map[string]bool)}
	var script workflowScript
	for index, raw := range strings.Split(source, "\n") {
		line := strings.TrimSpace(raw)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		field, expression, found := strings.Cut(line, "=")
		field = strings.TrimSpace(field)
		if !found || !token.IsIdentifier(field) || len(field) > 48 || field == "true" || field == "false" || field == "null" || c.names[field] {
			return nil, fmt.Errorf("第 %d 行需要唯一的字段名和等号", index+1)
		}
		if len(script) >= scriptMaxFields {
			return nil, errors.New("脚本最多输出 8 个字段")
		}
		parsed, err := parser.ParseExpr(strings.TrimSpace(expression))
		if err != nil {
			return nil, fmt.Errorf("第 %d 行表达式语法错误", index+1)
		}
		evaluate, err := c.compile(parsed, 1)
		if err != nil {
			return nil, fmt.Errorf("第 %d 行 %w", index+1, err)
		}
		script = append(script, scriptAssignment{index + 1, field, evaluate})
		c.names[field] = true
	}
	if len(script) == 0 {
		return nil, errors.New("脚本需要至少一个输出字段")
	}
	return script, nil
}

func (c *scriptCompiler) compile(node ast.Expr, depth int) (scriptExpression, error) {
	c.operations++
	if depth > scriptMaxDepth || c.operations > scriptMaxOperations {
		return nil, errors.New("表达式超过 10 层或 64 个操作")
	}
	switch n := node.(type) {
	case *ast.ParenExpr:
		return c.compile(n.X, depth+1)
	case *ast.BasicLit:
		value, err := readWorkflowScalar([]byte(n.Value))
		if err != nil {
			return nil, errors.New("常量应为 JSON 数字或双引号字符串")
		}
		return func(*scriptScope) (any, error) { return value, nil }, nil
	case *ast.Ident:
		name := n.Name
		switch name {
		case "true", "false", "null":
			value, _ := readWorkflowScalar([]byte(name))
			return func(*scriptScope) (any, error) { return value, nil }, nil
		}
		if !c.names[name] {
			return nil, errors.New("只能引用之前定义的字段")
		}
		return func(scope *scriptScope) (any, error) { return scope.fields[name], nil }, nil
	case *ast.UnaryExpr:
		op := n.Op
		if op != token.NOT && op != token.SUB {
			return nil, errors.New("仅支持取反和负号")
		}
		inner, err := c.compile(n.X, depth+1)
		if err != nil {
			return nil, err
		}
		return func(s *scriptScope) (any, error) {
			value, err := inner(s)
			if err != nil {
				return nil, err
			}
			if b, ok := value.(bool); ok && op == token.NOT {
				return !b, nil
			}
			if x, ok := value.(*big.Rat); ok && op == token.SUB {
				return new(big.Rat).Neg(x), nil
			}
			return nil, errScriptOperand
		}, nil
	case *ast.BinaryExpr:
		op := n.Op
		switch op {
		case token.ADD, token.SUB, token.MUL, token.QUO, token.EQL, token.NEQ, token.GTR, token.GEQ, token.LSS, token.LEQ, token.LAND, token.LOR:
		default:
			return nil, errors.New("不支持此运算符")
		}
		left, err := c.compile(n.X, depth+1)
		if err != nil {
			return nil, err
		}
		right, err := c.compile(n.Y, depth+1)
		if err != nil {
			return nil, err
		}
		return func(s *scriptScope) (any, error) {
			x, err := left(s)
			if err != nil {
				return nil, err
			}
			if op == token.LAND || op == token.LOR {
				b, ok := x.(bool)
				if !ok {
					return nil, errScriptOperand
				}
				if op == token.LAND && !b || op == token.LOR && b {
					return b, nil
				}
				y, err := right(s)
				if err != nil {
					return nil, err
				}
				if _, ok := y.(bool); !ok {
					return nil, errScriptOperand
				}
				return y, nil
			}
			y, err := right(s)
			if err != nil {
				return nil, err
			}
			return scriptBinary(op, x, y)
		}, nil
	case *ast.CallExpr:
		if fn, ok := n.Fun.(*ast.Ident); ok && n.Ellipsis == token.NoPos {
			return c.call(fn.Name, n.Args, depth)
		}
	}
	return nil, errors.New("只允许标量、运算符和内置函数")
}

func (c *scriptCompiler) call(name string, args []ast.Expr, depth int) (scriptExpression, error) {
	arity := map[string]int{"read": 1, "exists": 1, "fresh": 2, "choose": 3, "round": 2, "text": 1}
	if arity[name] == 0 || len(args) != arity[name] {
		return nil, errors.New("函数名或参数数量无效")
	}
	if name == "read" || name == "exists" || name == "fresh" {
		c.reads++
		if c.reads > scriptMaxReads {
			return nil, errors.New("每段最多读取 8 次事件字段")
		}
		lit, ok := args[0].(*ast.BasicLit)
		var pointer string
		if !ok || lit.Kind != token.STRING || json.Unmarshal([]byte(lit.Value), &pointer) != nil {
			return nil, errors.New("第一个参数需要固定 JSON 指针")
		}
		path, err := parseWorkflowPath(pointer)
		if err != nil {
			return nil, errors.New("事件路径无效或超过 8 层")
		}
		var ttl int64
		if name == "fresh" {
			seconds, ok := args[1].(*ast.BasicLit)
			if !ok || json.Unmarshal([]byte(seconds.Value), &ttl) != nil || ttl < 1 || ttl > 86400 {
				return nil, errors.New("时效须为 1 至 86400 的整数秒")
			}
		}
		return func(s *scriptScope) (any, error) {
			if time.Now().After(s.deadline) {
				return nil, errScriptBudget
			}
			raw, found := workflowLookup(s.event, path)
			if name == "exists" {
				return found, nil
			}
			if name == "fresh" {
				var stamp int64
				now := s.now.Unix()
				return found && len(raw) <= 20 && string(raw) != "null" && json.Unmarshal(raw, &stamp) == nil && stamp <= now && stamp > now-ttl, nil
			}
			if !found {
				return nil, errors.New("事件缺少所需字段")
			}
			value, err := readWorkflowScalar(raw)
			if err != nil {
				return nil, errors.New("事件字段需要受限的 JSON 标量")
			}
			return value, nil
		}, nil
	}
	parts := make([]scriptExpression, len(args))
	for i, arg := range args {
		expr, err := c.compile(arg, depth+1)
		if err != nil {
			return nil, err
		}
		parts[i] = expr
	}
	return func(s *scriptScope) (any, error) {
		value, err := parts[0](s)
		if err != nil {
			return nil, err
		}
		switch name {
		case "choose":
			cond, ok := value.(bool)
			if !ok {
				return nil, errScriptOperand
			}
			if cond {
				return parts[1](s)
			}
			return parts[2](s)
		case "round":
			number, ok := value.(*big.Rat)
			if !ok {
				return nil, errScriptOperand
			}
			digits, err := parts[1](s)
			if err != nil {
				return nil, err
			}
			count, ok := digits.(*big.Rat)
			if !ok || !count.IsInt() || !count.Num().IsInt64() || count.Num().Int64() < 0 || count.Num().Int64() > 9 {
				return nil, errors.New("小数位须为 0 至 9 的整数")
			}
			rounded, _ := new(big.Rat).SetString(number.FloatString(int(count.Num().Int64())))
			return rounded, nil
		case "text":
			if str, ok := value.(string); ok {
				return str, nil
			}
			if num, ok := value.(*big.Rat); ok {
				return scriptNumber(num)
			}
			data, err := json.Marshal(value)
			return string(data), err
		}
		return nil, errScriptOperand
	}, nil
}

func scriptBinary(op token.Token, left, right any) (any, error) {
	x, numericX := left.(*big.Rat)
	y, numericY := right.(*big.Rat)
	if op == token.EQL || op == token.NEQ {
		equal := left == right
		if numericX && numericY {
			equal = x.Cmp(y) == 0
		}
		return equal == (op == token.EQL), nil
	}
	if text, ok := left.(string); ok && op == token.ADD {
		other, ok := right.(string)
		if !ok {
			return nil, errScriptOperand
		}
		if len(text)+len(other) > scriptMaxText {
			return nil, errScriptText
		}
		return text + other, nil
	}
	if !numericX || !numericY {
		return nil, errScriptOperand
	}
	result := new(big.Rat)
	switch op {
	case token.GTR:
		return x.Cmp(y) > 0, nil
	case token.GEQ:
		return x.Cmp(y) >= 0, nil
	case token.LSS:
		return x.Cmp(y) < 0, nil
	case token.LEQ:
		return x.Cmp(y) <= 0, nil
	case token.ADD:
		result.Add(x, y)
	case token.SUB:
		result.Sub(x, y)
	case token.MUL:
		result.Mul(x, y)
	case token.QUO:
		if y.Sign() == 0 {
			return nil, errors.New("除数不能为零")
		}
		result.Quo(x, y)
	default:
		return nil, errScriptOperand
	}
	if result.Num().BitLen() > scriptNumberBits || result.Denom().BitLen() > scriptNumberBits {
		return nil, errScriptNumber
	}
	return result, nil
}

func scriptNumber(value *big.Rat) (string, error) {
	out := strings.TrimRight(strings.TrimRight(value.FloatString(9), "0"), ".")
	if out == "-0" {
		out = "0"
	}
	if len(out) > 64 {
		return "", errScriptNumber
	}
	return out, nil
}

func (script workflowScript) run(ctx context.Context, payload []byte, at time.Time) ([]byte, int, error) {
	scope := scriptScope{event: payload, now: at, deadline: time.Now().Add(50 * time.Millisecond), fields: make(map[string]any, len(script))}
	output := make(map[string]any, len(script))
	for _, assignment := range script {
		if ctx.Err() != nil || time.Now().After(scope.deadline) {
			return nil, assignment.line, errScriptBudget
		}
		value, err := assignment.evaluate(&scope)
		if err != nil {
			return nil, assignment.line, err
		}
		scope.fields[assignment.field] = value
		if n, ok := value.(*big.Rat); ok {
			text, err := scriptNumber(n)
			if err != nil {
				return nil, assignment.line, err
			}
			value = json.Number(text)
		}
		output[assignment.field] = value
	}
	data, err := json.Marshal(output)
	if err != nil || len(data) > WorkflowGraphMaxPayload {
		return nil, 0, errors.New("脚本输出超过 4 KiB")
	}
	if ctx.Err() != nil || time.Now().After(scope.deadline) {
		return nil, 0, errScriptBudget
	}
	return data, 0, nil
}
