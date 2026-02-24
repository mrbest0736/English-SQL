// Package esql – vm.go
// Bytecode VM: compiles English-SQL AST to a stack-based bytecode format
// (.esqlbc) and provides an interpreter that runs without a C compiler.
//
// Instruction format (each instruction is one byte opcode + optional operands):
//
//	PUSH_STR  <uint32 len> <bytes>   – push string literal
//	PUSH_NUM  <float64 LE>           – push number literal
//	PUSH_BOOL <byte 0/1>             – push boolean
//	PUSH_NULL                        – push null/undefined value
//	LOAD      <uint16 name-idx>      – push variable value
//	STORE     <uint16 name-idx>      – pop → store variable
//	ADD, SUB, MUL, DIV, MOD          – arithmetic
//	EQ, NEQ, LT, GT, LE, GE         – comparison (→ bool on stack)
//	AND, OR, NOT                     – boolean logic
//	JMP       <int32 offset>         – unconditional jump (relative)
//	JZ        <int32 offset>         – jump if TOS == false/0/""
//	JNZ       <int32 offset>         – jump if TOS != false/0/""
//	CALL      <uint16 name-idx> <byte argc> – call task
//	RET                              – return from task (pops call frame)
//	PRINT                            – pop and print TOS
//	SHOW_CSV  <uint16 path-idx>      – print a CSV file path (runtime op)
//	HALT                             – stop execution
//
// String pool: all string constants (variable names, task names, file paths,
// literal strings) are collected into a string table and referenced by index.
// This keeps instructions compact and makes serialisation straightforward.
package esql

import (
	"encoding/binary"
	"fmt"
	"math"
	"os"
	"strings"
)

// -----------------------------------------------------------------------
// Opcode constants
// -----------------------------------------------------------------------

// Opcode is a single VM instruction byte.
type Opcode byte

const (
	OpPushStr  Opcode = iota // PUSH_STR  len:u32 bytes
	OpPushNum                // PUSH_NUM  f64 LE
	OpPushBool               // PUSH_BOOL 0/1
	OpPushNull               // PUSH_NULL
	OpLoad                   // LOAD  idx:u16
	OpStore                  // STORE idx:u16
	OpAdd                    // ADD
	OpSub                    // SUB
	OpMul                    // MUL
	OpDiv                    // DIV
	OpMod                    // MOD
	OpEq                     // EQ
	OpNeq                    // NEQ
	OpLt                     // LT
	OpGt                     // GT
	OpLe                     // LE
	OpGe                     // GE
	OpAnd                    // AND
	OpOr                     // OR
	OpNot                    // NOT
	OpJmp                    // JMP offset:i32
	OpJz                     // JZ  offset:i32
	OpJnz                    // JNZ offset:i32
	OpCall                   // CALL name-idx:u16 argc:u8
	OpRet                    // RET
	OpPrint                  // PRINT
	OpShowCSV                // SHOW_CSV path-idx:u16
	OpHalt                   // HALT
)

var opNames = [...]string{
	"PUSH_STR", "PUSH_NUM", "PUSH_BOOL", "PUSH_NULL",
	"LOAD", "STORE",
	"ADD", "SUB", "MUL", "DIV", "MOD",
	"EQ", "NEQ", "LT", "GT", "LE", "GE",
	"AND", "OR", "NOT",
	"JMP", "JZ", "JNZ",
	"CALL", "RET", "PRINT", "SHOW_CSV", "HALT",
}

// -----------------------------------------------------------------------
// Bytecode chunk
// -----------------------------------------------------------------------

// Chunk holds the bytecode for one compilation unit.
type Chunk struct {
	Code       []byte              // raw instruction bytes
	Strings    []string            // string pool (names + literals)
	Tasks      map[string]int      // task name → entry offset in Code
	TaskParams map[string][]string // task name → ordered parameter names
}

// NewChunk creates an empty bytecode chunk.
func NewChunk() *Chunk {
	return &Chunk{
		Tasks:      make(map[string]int),
		TaskParams: make(map[string][]string),
	}
}

// internString returns the index of s in the string pool, inserting if absent.
func (c *Chunk) internString(s string) uint16 {
	for i, v := range c.Strings {
		if v == s {
			return uint16(i)
		}
	}
	idx := uint16(len(c.Strings))
	c.Strings = append(c.Strings, s)
	return idx
}

// emit appends bytes to the code buffer.
func (c *Chunk) emit(bytes ...byte) int {
	pos := len(c.Code)
	c.Code = append(c.Code, bytes...)
	return pos
}

func (c *Chunk) emitOp(op Opcode) int { return c.emit(byte(op)) }

func (c *Chunk) emitU16(v uint16) {
	c.Code = append(c.Code, byte(v), byte(v>>8))
}

func (c *Chunk) emitU32(v uint32) {
	b := [4]byte{}
	binary.LittleEndian.PutUint32(b[:], v)
	c.Code = append(c.Code, b[:]...)
}

func (c *Chunk) emitI32(v int32) {
	b := [4]byte{}
	binary.LittleEndian.PutUint32(b[:], uint32(v))
	c.Code = append(c.Code, b[:]...)
}

func (c *Chunk) emitF64(v float64) {
	b := [8]byte{}
	binary.LittleEndian.PutUint64(b[:], math.Float64bits(v))
	c.Code = append(c.Code, b[:]...)
}

// patchI32 overwrites the int32 at offset with v (for backpatching jumps).
func (c *Chunk) patchI32(offset int, v int32) {
	binary.LittleEndian.PutUint32(c.Code[offset:], uint32(v))
}

// -----------------------------------------------------------------------
// Compiler: AST → Chunk
// -----------------------------------------------------------------------

// VMCompiler converts an AST into bytecode.
type VMCompiler struct {
	chunk *Chunk
}

// CompileToVM compiles the given AST root node into a Chunk.
func CompileToVM(root *Node) (*Chunk, error) {
	vc := &VMCompiler{chunk: NewChunk()}
	if err := vc.compileNode(root); err != nil {
		return nil, err
	}
	vc.chunk.emitOp(OpHalt)
	return vc.chunk, nil
}

func (vc *VMCompiler) compileNode(n *Node) error {
	if n == nil {
		return nil
	}
	c := vc.chunk
	switch n.Kind {
	case NodeProgram, NodeBlock:
		for _, child := range n.Children {
			if err := vc.compileNode(child); err != nil {
				return err
			}
		}

	case NodePrint:
		if len(n.Children) > 0 {
			if err := vc.compileNode(n.Children[0]); err != nil {
				return err
			}
		} else {
			idx := c.internString(n.SVal)
			c.emitOp(OpPushStr)
			c.emitU32(uint32(len(c.Strings[idx])))
			c.Code = append(c.Code, []byte(c.Strings[idx])...)
		}
		c.emitOp(OpPrint)

	case NodeShow:
		idx := c.internString(n.SVal)
		c.emitOp(OpShowCSV)
		c.emitU16(idx)

	case NodeSetVar:
		// Compile RHS expression (first child) then STORE variable.
		if len(n.Children) > 0 {
			if err := vc.compileNode(n.Children[0]); err != nil {
				return err
			}
		} else {
			// No children: push SVal as string or NVal as number.
			if n.TypeHint == "number" || n.TypeHint == "int" || n.TypeHint == "float" {
				c.emitOp(OpPushNum)
				c.emitF64(n.NVal)
			} else {
				sIdx := c.internString(n.SVal)
				c.emitOp(OpPushStr)
				c.emitU32(uint32(len(c.Strings[sIdx])))
				c.Code = append(c.Code, []byte(c.Strings[sIdx])...)
			}
		}
		varIdx := c.internString(n.SVal)
		c.emitOp(OpStore)
		c.emitU16(varIdx)

	case NodeExpr:
		// Leaf expression: number, string, bool, or variable reference.
		switch {
		case n.SVal == "true":
			c.emitOp(OpPushBool)
			c.emit(1)
		case n.SVal == "false":
			c.emitOp(OpPushBool)
			c.emit(0)
		case n.TypeHint == "number" || n.TypeHint == "int" || n.TypeHint == "float":
			c.emitOp(OpPushNum)
			c.emitF64(n.NVal)
		case n.SVal != "" && n.NVal != 0:
			// number stored in NVal with string rep in SVal
			c.emitOp(OpPushNum)
			c.emitF64(n.NVal)
		default:
			// variable reference or string literal
			sIdx := c.internString(n.SVal)
			c.emitOp(OpLoad)
			c.emitU16(sIdx)
		}

	case NodeArith:
		if len(n.Children) == 2 {
			if err := vc.compileNode(n.Children[0]); err != nil {
				return err
			}
			if err := vc.compileNode(n.Children[1]); err != nil {
				return err
			}
		}
		switch n.AriOp {
		case ArithAdd:
			c.emitOp(OpAdd)
		case ArithSub:
			c.emitOp(OpSub)
		case ArithMul:
			c.emitOp(OpMul)
		case ArithDiv:
			c.emitOp(OpDiv)
		case ArithMod:
			c.emitOp(OpMod)
		}

	case NodeSimpleCond:
		// Push LHS (variable), push RHS (literal or var), then comparison op.
		lhsIdx := c.internString(n.SVal)
		c.emitOp(OpLoad)
		c.emitU16(lhsIdx)
		if len(n.Children) > 0 {
			if err := vc.compileNode(n.Children[0]); err != nil {
				return err
			}
		}
		switch n.Cmp {
		case CmpEqualTo:
			c.emitOp(OpEq)
		case CmpNotEqualTo:
			c.emitOp(OpNeq)
		case CmpGreaterThan:
			c.emitOp(OpGt)
		case CmpLessThan:
			c.emitOp(OpLt)
		}

	case NodeIfElse:
		// Children: [0]=condition, [1]=then-block, [2]=else-block (optional)
		if len(n.Children) < 2 {
			return fmt.Errorf("L%d: if-else node has too few children", n.Line)
		}
		if err := vc.compileNode(n.Children[0]); err != nil {
			return err
		}
		// JZ → else or end; emit a zero offset that is backpatched below.
		c.emitOp(OpJz)
		jzPos := len(c.Code)
		c.emitI32(0)

		if err := vc.compileNode(n.Children[1]); err != nil {
			return err
		}

		if len(n.Children) >= 3 {
			// JMP → end (skip else)
			c.emitOp(OpJmp)
			jmpPos := len(c.Code)
			c.emitI32(0)
			// patch JZ
			c.patchI32(jzPos, int32(len(c.Code)-jzPos-4))
			if err := vc.compileNode(n.Children[2]); err != nil {
				return err
			}
			// patch JMP
			c.patchI32(jmpPos, int32(len(c.Code)-jmpPos-4))
		} else {
			c.patchI32(jzPos, int32(len(c.Code)-jzPos-4))
		}

	case NodeRepeat:
		// repeat N times: children[0] = body block.
		// We use a per-line VM counter variable to allow nested repeats.
		ctrName := fmt.Sprintf("__ctr_%d", n.Line)
		ctrIdx := c.internString(ctrName)

		// Initialise counter to 0.
		c.emitOp(OpPushNum)
		c.emitF64(0)
		c.emitOp(OpStore)
		c.emitU16(ctrIdx)

		// Loop header: load counter, push limit, compare.
		checkPos := len(c.Code)
		c.emitOp(OpLoad)
		c.emitU16(ctrIdx)
		c.emitOp(OpPushNum)
		c.emitF64(n.NVal)
		c.emitOp(OpLt)
		c.emitOp(OpJz)
		exitJz := len(c.Code)
		c.emitI32(0)

		// body
		if len(n.Children) > 0 {
			if err := vc.compileNode(n.Children[0]); err != nil {
				return err
			}
		}

		// increment counter
		c.emitOp(OpLoad)
		c.emitU16(ctrIdx)
		c.emitOp(OpPushNum)
		c.emitF64(1)
		c.emitOp(OpAdd)
		c.emitOp(OpStore)
		c.emitU16(ctrIdx)

		// jump back
		c.emitOp(OpJmp)
		c.emitI32(int32(checkPos - len(c.Code) - 4))

		// patch exit
		c.patchI32(exitJz, int32(len(c.Code)-exitJz-4))

	case NodeDefineTask:
		// Record entry point, capture parameter names, and compile body.
		entry := len(c.Code)
		c.Tasks[n.SVal] = entry
		if len(n.Params) > 0 {
			names := make([]string, len(n.Params))
			for i, p := range n.Params {
				names[i] = p.Name
			}
			c.TaskParams[n.SVal] = names
		}
		if len(n.Children) > 0 {
			if err := vc.compileNode(n.Children[0]); err != nil {
				return err
			}
		}
		c.emitOp(OpRet)

	case NodeRunTask:
		// Compile arguments onto the stack (left-to-right), then CALL.
		for _, arg := range n.Children {
			if err := vc.compileNode(arg); err != nil {
				return err
			}
		}
		idx := c.internString(n.SVal)
		c.emitOp(OpCall)
		c.emitU16(idx)
		c.emit(byte(len(n.Children))) // argc

	default:
		// Unsupported node: compile children silently to stay resilient.
		for _, child := range n.Children {
			if err := vc.compileNode(child); err != nil {
				return err
			}
		}
	}
	return nil
}

// -----------------------------------------------------------------------
// Serialisation (.esqlbc file format)
// -----------------------------------------------------------------------
//
// File layout:
//   4 bytes magic  "ESBC"
//   4 bytes version (uint32 LE) = 1
//   4 bytes string-pool count N (uint32 LE)
//   for each string: uint32 len, then bytes
//   4 bytes task-map count M
//   for each task: uint16 name-idx, uint32 offset
//   4 bytes code length
//   code bytes

const bcMagic = "ESBC"
const bcVersion = uint32(2)

// WriteChunk serialises a Chunk to a binary .esqlbc file.
func WriteChunk(path string, c *Chunk) error {
	f, err := os.Create(path)
	if err != nil {
		return err
	}
	defer f.Close()

	// Pre-intern all strings that will be referenced in the tasks and task-params
	// sections so they exist in the string pool before we write it.
	for name := range c.Tasks {
		c.internString(name)
	}
	for taskName, params := range c.TaskParams {
		c.internString(taskName)
		for _, p := range params {
			c.internString(p)
		}
	}

	w := func(b []byte) {
		_, _ = f.Write(b)
	}
	u32 := func(v uint32) {
		b := [4]byte{}
		binary.LittleEndian.PutUint32(b[:], v)
		w(b[:])
	}
	u16 := func(v uint16) {
		b := [2]byte{}
		binary.LittleEndian.PutUint16(b[:], v)
		w(b[:])
	}

	w([]byte(bcMagic))
	u32(bcVersion)

	// string pool
	u32(uint32(len(c.Strings)))
	for _, s := range c.Strings {
		bs := []byte(s)
		u32(uint32(len(bs)))
		w(bs)
	}

	// task map
	u32(uint32(len(c.Tasks)))
	for name, offset := range c.Tasks {
		idx := c.internString(name)
		u16(idx)
		u32(uint32(offset))
	}

	// task params (name → []param-name)
	u32(uint32(len(c.TaskParams)))
	for taskName, params := range c.TaskParams {
		taskIdx := c.internString(taskName)
		u16(taskIdx)
		u32(uint32(len(params)))
		for _, pName := range params {
			pIdx := c.internString(pName)
			u16(pIdx)
		}
	}

	// code
	u32(uint32(len(c.Code)))
	w(c.Code)

	return nil
}

// ReadChunk deserialises a .esqlbc file into a Chunk.
func ReadChunk(path string) (*Chunk, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	if len(data) < 4 || string(data[:4]) != bcMagic {
		return nil, fmt.Errorf("not a valid .esqlbc file: bad magic")
	}
	pos := 4

	r32 := func() uint32 {
		v := binary.LittleEndian.Uint32(data[pos:])
		pos += 4
		return v
	}
	r16 := func() uint16 {
		v := binary.LittleEndian.Uint16(data[pos:])
		pos += 2
		return v
	}

	version := r32()
	if version != bcVersion {
		return nil, fmt.Errorf("unsupported .esqlbc version %d (expected %d)", version, bcVersion)
	}

	c := NewChunk()

	// string pool
	nStrings := r32()
	c.Strings = make([]string, nStrings)
	for i := range c.Strings {
		l := r32()
		c.Strings[i] = string(data[pos : pos+int(l)])
		pos += int(l)
	}

	// task map
	nTasks := r32()
	for range nTasks {
		nameIdx := r16()
		offset := r32()
		name := ""
		if int(nameIdx) < len(c.Strings) {
			name = c.Strings[nameIdx]
		}
		c.Tasks[name] = int(offset)
	}

	// task params
	nParams := r32()
	for range nParams {
		taskNameIdx := r16()
		taskName := ""
		if int(taskNameIdx) < len(c.Strings) {
			taskName = c.Strings[taskNameIdx]
		}
		pCount := r32()
		names := make([]string, pCount)
		for i := range names {
			pIdx := r16()
			if int(pIdx) < len(c.Strings) {
				names[i] = c.Strings[pIdx]
			}
		}
		if taskName != "" {
			c.TaskParams[taskName] = names
		}
	}

	// code
	codeLen := r32()
	c.Code = data[pos : pos+int(codeLen)]

	return c, nil
}

// -----------------------------------------------------------------------
// Interpreter / VM
// -----------------------------------------------------------------------

// VMValue holds a runtime value on the stack.
type VMValue struct {
	Num  float64
	Str  string
	Bool bool
	Kind VMValueKind
}

// VMValueKind identifies the type of a VMValue.
type VMValueKind byte

const (
	VMNull VMValueKind = iota
	VMNum
	VMStr
	VMBool
)

// -----------------------------------------------------------------------
// VM state
// -----------------------------------------------------------------------

// VM is the bytecode interpreter.
type VM struct {
	chunk   *Chunk
	ip      int
	stack   []VMValue
	vars    map[string]VMValue
	callStk []callFrame
}

type callFrame struct {
	returnIP int
}

// NewVM creates a VM ready to execute the given chunk.
func NewVM(chunk *Chunk) *VM {
	return &VM{
		chunk: chunk,
		vars:  make(map[string]VMValue),
	}
}

func (vm *VM) push(v VMValue) { vm.stack = append(vm.stack, v) }
func (vm *VM) pop() VMValue {
	if len(vm.stack) == 0 {
		return VMValue{Kind: VMNull}
	}
	v := vm.stack[len(vm.stack)-1]
	vm.stack = vm.stack[:len(vm.stack)-1]
	return v
}
func (vm *VM) peek() VMValue {
	if len(vm.stack) == 0 {
		return VMValue{Kind: VMNull}
	}
	return vm.stack[len(vm.stack)-1]
}
func (vm *VM) readByte() byte {
	b := vm.chunk.Code[vm.ip]
	vm.ip++
	return b
}
func (vm *VM) readU16() uint16 {
	v := binary.LittleEndian.Uint16(vm.chunk.Code[vm.ip:])
	vm.ip += 2
	return v
}
func (vm *VM) readU32() uint32 {
	v := binary.LittleEndian.Uint32(vm.chunk.Code[vm.ip:])
	vm.ip += 4
	return v
}
func (vm *VM) readI32() int32 {
	v := int32(binary.LittleEndian.Uint32(vm.chunk.Code[vm.ip:]))
	vm.ip += 4
	return v
}
func (vm *VM) readF64() float64 {
	v := math.Float64frombits(binary.LittleEndian.Uint64(vm.chunk.Code[vm.ip:]))
	vm.ip += 8
	return v
}
func (vm *VM) str(idx uint16) string {
	if int(idx) < len(vm.chunk.Strings) {
		return vm.chunk.Strings[idx]
	}
	return ""
}
func vmAdd(a, b VMValue) VMValue {
	if a.Kind == VMNum && b.Kind == VMNum {
		return VMValue{Kind: VMNum, Num: a.Num + b.Num}
	}
	return VMValue{Kind: VMStr, Str: vmStr(a) + vmStr(b)}
}
func vmStr(v VMValue) string {
	switch v.Kind {
	case VMNum:
		return fmt.Sprintf("%g", v.Num)
	case VMStr:
		return v.Str
	case VMBool:
		if v.Bool {
			return "true"
		}
		return "false"
	default:
		return "null"
	}
}
func vmTruthy(v VMValue) bool {
	switch v.Kind {
	case VMNum:
		return v.Num != 0
	case VMStr:
		return v.Str != "" && v.Str != "false"
	case VMBool:
		return v.Bool
	default:
		return false
	}
}

// Run executes the bytecode starting at ip=0 and returns an error on failure.
func (vm *VM) Run() error {
	c := vm.chunk
	for vm.ip < len(c.Code) {
		op := Opcode(vm.readByte())
		switch op {
		case OpPushStr:
			l := vm.readU32()
			s := string(c.Code[vm.ip : vm.ip+int(l)])
			vm.ip += int(l)
			vm.push(VMValue{Kind: VMStr, Str: s})

		case OpPushNum:
			f := vm.readF64()
			vm.push(VMValue{Kind: VMNum, Num: f})

		case OpPushBool:
			b := vm.readByte()
			vm.push(VMValue{Kind: VMBool, Bool: b != 0})

		case OpPushNull:
			vm.push(VMValue{Kind: VMNull})

		case OpLoad:
			idx := vm.readU16()
			name := vm.str(idx)
			v, ok := vm.vars[name]
			if !ok {
				v = VMValue{Kind: VMNull}
			}
			vm.push(v)

		case OpStore:
			idx := vm.readU16()
			name := vm.str(idx)
			vm.vars[name] = vm.pop()

		case OpAdd:
			b, a := vm.pop(), vm.pop()
			vm.push(vmAdd(a, b))
		case OpSub:
			b, a := vm.pop(), vm.pop()
			vm.push(VMValue{Kind: VMNum, Num: a.Num - b.Num})
		case OpMul:
			b, a := vm.pop(), vm.pop()
			vm.push(VMValue{Kind: VMNum, Num: a.Num * b.Num})
		case OpDiv:
			b, a := vm.pop(), vm.pop()
			if b.Num == 0 {
				return fmt.Errorf("VM: division by zero at ip=%d", vm.ip)
			}
			vm.push(VMValue{Kind: VMNum, Num: a.Num / b.Num})
		case OpMod:
			b, a := vm.pop(), vm.pop()
			vm.push(VMValue{Kind: VMNum, Num: float64(int64(a.Num) % int64(b.Num))})
		case OpEq:
			b, a := vm.pop(), vm.pop()
			vm.push(VMValue{Kind: VMBool, Bool: vmStr(a) == vmStr(b)})
		case OpNeq:
			b, a := vm.pop(), vm.pop()
			vm.push(VMValue{Kind: VMBool, Bool: vmStr(a) != vmStr(b)})
		case OpLt:
			b, a := vm.pop(), vm.pop()
			vm.push(VMValue{Kind: VMBool, Bool: a.Num < b.Num})
		case OpGt:
			b, a := vm.pop(), vm.pop()
			vm.push(VMValue{Kind: VMBool, Bool: a.Num > b.Num})
		case OpLe:
			b, a := vm.pop(), vm.pop()
			vm.push(VMValue{Kind: VMBool, Bool: a.Num <= b.Num})
		case OpGe:
			b, a := vm.pop(), vm.pop()
			vm.push(VMValue{Kind: VMBool, Bool: a.Num >= b.Num})
		case OpAnd:
			b, a := vm.pop(), vm.pop()
			vm.push(VMValue{Kind: VMBool, Bool: vmTruthy(a) && vmTruthy(b)})
		case OpOr:
			b, a := vm.pop(), vm.pop()
			vm.push(VMValue{Kind: VMBool, Bool: vmTruthy(a) || vmTruthy(b)})
		case OpNot:
			a := vm.pop()
			vm.push(VMValue{Kind: VMBool, Bool: !vmTruthy(a)})

		case OpJmp:
			offset := vm.readI32()
			vm.ip += int(offset)
		case OpJz:
			offset := vm.readI32()
			if !vmTruthy(vm.pop()) {
				vm.ip += int(offset)
			}
		case OpJnz:
			offset := vm.readI32()
			if vmTruthy(vm.pop()) {
				vm.ip += int(offset)
			}

		case OpCall:
			nameIdx := vm.readU16()
			argc := int(vm.readByte())
			name := vm.str(nameIdx)
			target, ok := c.Tasks[name]
			if !ok {
				return fmt.Errorf("VM: undefined task %q at ip=%d", name, vm.ip)
			}
			// Bind arguments to the task's parameter names.
			// Arguments were pushed left-to-right; pop them right-to-left
			// so args[0] corresponds to the first parameter.
			if argc > 0 {
				args := make([]VMValue, argc)
				for i := argc - 1; i >= 0; i-- {
					args[i] = vm.pop()
				}
				if params, ok2 := c.TaskParams[name]; ok2 {
					for i, v := range args {
						if i < len(params) {
							vm.vars[params[i]] = v
						}
					}
				}
			}
			vm.callStk = append(vm.callStk, callFrame{returnIP: vm.ip})
			vm.ip = target

		case OpRet:
			if len(vm.callStk) == 0 {
				return nil // top-level return
			}
			frame := vm.callStk[len(vm.callStk)-1]
			vm.callStk = vm.callStk[:len(vm.callStk)-1]
			vm.ip = frame.returnIP

		case OpPrint:
			v := vm.pop()
			fmt.Println(vmStr(v))

		case OpShowCSV:
			pathIdx := vm.readU16()
			path := vm.str(pathIdx)
			fmt.Printf("[VM] show csv: %s\n", path)

		case OpHalt:
			return nil

		default:
			return fmt.Errorf("VM: unknown opcode %d at ip=%d", op, vm.ip-1)
		}
	}
	return nil
}

// -----------------------------------------------------------------------
// Disassembler
// -----------------------------------------------------------------------

// DisassembleChunk returns a human-readable listing of the bytecode.
func DisassembleChunk(c *Chunk) string {
	var sb strings.Builder
	sb.WriteString("=== String Pool ===\n")
	for i, s := range c.Strings {
		sb.WriteString(fmt.Sprintf("  [%d] %q\n", i, s))
	}
	sb.WriteString("=== Tasks ===\n")
	for name, off := range c.Tasks {
		sb.WriteString(fmt.Sprintf("  %q → offset %d\n", name, off))
	}
	sb.WriteString("=== Code ===\n")
	ip := 0
	code := c.Code
	n := len(code)
	for ip < n {
		start := ip
		op := Opcode(code[ip])
		ip++
		name := fmt.Sprintf("OP(%d)", op)
		if int(op) < len(opNames) {
			name = opNames[op]
		}
		var args string
		switch op {
		case OpPushStr:
			if ip+4 > n {
				break
			}
			l := int(binary.LittleEndian.Uint32(code[ip:]))
			ip += 4
			s := ""
			if ip+l <= n {
				s = string(code[ip : ip+l])
				ip += l
			}
			args = fmt.Sprintf("%q", s)
		case OpPushNum:
			if ip+8 <= n {
				f := math.Float64frombits(binary.LittleEndian.Uint64(code[ip:]))
				ip += 8
				args = fmt.Sprintf("%g", f)
			}
		case OpPushBool:
			if ip < n {
				args = fmt.Sprintf("%v", code[ip] != 0)
				ip++
			}
		case OpLoad, OpStore, OpShowCSV:
			if ip+2 <= n {
				idx := binary.LittleEndian.Uint16(code[ip:])
				ip += 2
				s := ""
				if int(idx) < len(c.Strings) {
					s = c.Strings[idx]
				}
				args = fmt.Sprintf("[%d] %q", idx, s)
			}
		case OpJmp, OpJz, OpJnz:
			if ip+4 <= n {
				offset := int32(binary.LittleEndian.Uint32(code[ip:]))
				ip += 4
				args = fmt.Sprintf("%+d → %d", offset, ip+int(offset))
			}
		case OpCall:
			if ip+3 <= n {
				idx := binary.LittleEndian.Uint16(code[ip:])
				ip += 2
				argc := code[ip]
				ip++
				s := ""
				if int(idx) < len(c.Strings) {
					s = c.Strings[idx]
				}
				args = fmt.Sprintf("%q argc=%d", s, argc)
			}
		}
		sb.WriteString(fmt.Sprintf("%04d  %-12s %s\n", start, name, args))
	}
	return sb.String()
}

// -----------------------------------------------------------------------
// CLI entrypoint
// -----------------------------------------------------------------------

// RunBytecodeFile compiles and runs (or dumps) a compiled .esqlbc file.
// If dump is true, disassemble and print instead of executing.
func RunBytecodeFile(bcPath string, dump bool) error {
	c, err := ReadChunk(bcPath)
	if err != nil {
		return fmt.Errorf("load %q: %w", bcPath, err)
	}
	if dump {
		fmt.Print(DisassembleChunk(c))
		return nil
	}
	vm := NewVM(c)
	return vm.Run()
}
