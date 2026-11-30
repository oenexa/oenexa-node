package vm

import (
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
	"math"
)

const gasImportName = "__onxc_gas"

type wasmSection struct {
	id      byte
	payload []byte
}

// InstrumentGas parses a valid WASM binary and injects deterministic basic-block
// gas calls to imported `env.__onxc_gas(i64)` at function entries and inside all
// blocks/loops/branches so infinite loops and tight compute terminate identically
// across validators without relying on non-deterministic wall-clock timeouts.
func InstrumentGas(code []byte) ([]byte, error) {
	if len(code) < 8 || !bytes.Equal(code[:8], []byte{0x00, 'a', 's', 'm', 0x01, 0x00, 0x00, 0x00}) {
		return nil, errors.New("invalid WASM magic/version")
	}

	var sections []wasmSection
	pos := 8
	hasCode := false
	for pos < len(code) {
		secID := code[pos]
		pos++
		secLen, n, err := readULEB128(code[pos:])
		if err != nil {
			return nil, fmt.Errorf("section %d length: %w", secID, err)
		}
		pos += n
		if pos > len(code) || int64(secLen) > int64(len(code)-pos) {
			return nil, fmt.Errorf("section %d truncated", secID)
		}
		payload := code[pos : pos+int(secLen)]
		pos += int(secLen)
		if secID == 10 {
			hasCode = true
		}
		sections = append(sections, wasmSection{id: secID, payload: payload})
	}

	// Empty modules with no function bodies cannot execute any instructions or loops.
	if !hasCode {
		out := make([]byte, len(code))
		copy(out, code)
		return out, nil
	}

	// 1. Ensure (i64)->() type exists in Type section (id=1).
	gasTypeIdx := uint32(0)
	typeSecIdx := -1
	for i := range sections {
		if sections[i].id == 1 {
			typeSecIdx = i
			break
		}
	}
	if typeSecIdx < 0 {
		newTypeSec := []byte{0x01, 0x60, 0x01, 0x7e, 0x00}
		sections = insertSectionOrdered(sections, wasmSection{id: 1, payload: newTypeSec})
	} else {
		updated, idx, err := ensureGasType(sections[typeSecIdx].payload)
		if err != nil {
			return nil, fmt.Errorf("type section: %w", err)
		}
		sections[typeSecIdx].payload = updated
		gasTypeIdx = idx
	}

	// 2. Append env.__onxc_gas import at the end of Import section (id=2).
	impSecIdx := -1
	for i := range sections {
		if sections[i].id == 2 {
			impSecIdx = i
			break
		}
	}
	var numFuncImports uint32
	if impSecIdx < 0 {
		var buf []byte
		buf = append(buf, 0x01) // count=1
		buf = appendGasImportEntry(buf, gasTypeIdx)
		sections = insertSectionOrdered(sections, wasmSection{id: 2, payload: buf})
		numFuncImports = 0
	} else {
		updated, cnt, err := appendGasImport(sections[impSecIdx].payload, gasTypeIdx)
		if err != nil {
			return nil, fmt.Errorf("import section: %w", err)
		}
		sections[impSecIdx].payload = updated
		numFuncImports = cnt
	}
	gasFuncIdx := numFuncImports

	// 3. Rewrite function indices >= numFuncImports (shift +1) across sections 6,7,8,9,10.
	for i := range sections {
		switch sections[i].id {
		case 6:
			rewritten, err := shiftGlobalInitFuncs(sections[i].payload, numFuncImports)
			if err != nil {
				return nil, fmt.Errorf("global section: %w", err)
			}
			sections[i].payload = rewritten
		case 7:
			rewritten, err := shiftExportFuncs(sections[i].payload, numFuncImports)
			if err != nil {
				return nil, fmt.Errorf("export section: %w", err)
			}
			sections[i].payload = rewritten
		case 8:
			rewritten, err := shiftStartFunc(sections[i].payload, numFuncImports)
			if err != nil {
				return nil, fmt.Errorf("start section: %w", err)
			}
			sections[i].payload = rewritten
		case 9:
			rewritten, err := shiftElementFuncs(sections[i].payload, numFuncImports)
			if err != nil {
				return nil, fmt.Errorf("element section: %w", err)
			}
			sections[i].payload = rewritten
		case 10:
			rewritten, err := instrumentCodeSection(sections[i].payload, numFuncImports, gasFuncIdx)
			if err != nil {
				return nil, fmt.Errorf("code section: %w", err)
			}
			sections[i].payload = rewritten
		}
	}

	out := make([]byte, 0, len(code)+128)
	out = append(out, 0x00, 'a', 's', 'm', 0x01, 0x00, 0x00, 0x00)
	for _, s := range sections {
		out = append(out, s.id)
		out = appendULEB128(out, uint32(len(s.payload))) // #nosec G115 -- payload bounded by MaxWASMBytes
		out = append(out, s.payload...)
	}
	return out, nil
}

func insertSectionOrdered(sections []wasmSection, s wasmSection) []wasmSection {
	for i, existing := range sections {
		if existing.id != 0 && existing.id > s.id {
			res := make([]wasmSection, 0, len(sections)+1)
			res = append(res, sections[:i]...)
			res = append(res, s)
			res = append(res, sections[i:]...)
			return res
		}
	}
	return append(sections, s)
}

func ensureGasType(payload []byte) ([]byte, uint32, error) {
	cnt, pos, err := readULEB128(payload)
	if err != nil {
		return nil, 0, err
	}
	for i := uint32(0); i < cnt; i++ {
		if pos >= len(payload) || payload[pos] != 0x60 {
			return nil, 0, errors.New("unsupported type entry")
		}
		start := pos
		pos++
		pLen, n, err := readULEB128(payload[pos:])
		if err != nil {
			return nil, 0, err
		}
		pos += n
		if pos+int(pLen) > len(payload) {
			return nil, 0, errors.New("truncated param types")
		}
		pos += int(pLen)
		rLen, n, err := readULEB128(payload[pos:])
		if err != nil {
			return nil, 0, err
		}
		pos += n
		if pos+int(rLen) > len(payload) {
			return nil, 0, errors.New("truncated result types")
		}
		pos += int(rLen)

		if bytes.Equal(payload[start:pos], []byte{0x60, 0x01, 0x7e, 0x00}) {
			return payload, i, nil
		}
	}

	var out []byte
	out = appendULEB128(out, cnt+1)
	out = append(out, payload[func() int { _, n, _ := readULEB128(payload); return n }():]...)
	out = append(out, 0x60, 0x01, 0x7e, 0x00)
	return out, cnt, nil
}

func appendGasImportEntry(buf []byte, typeIdx uint32) []byte {
	buf = appendName(buf, "env")
	buf = appendName(buf, gasImportName)
	buf = append(buf, 0x00)
	return appendULEB128(buf, typeIdx)
}

func appendGasImport(payload []byte, gasTypeIdx uint32) ([]byte, uint32, error) {
	cnt, pos, err := readULEB128(payload)
	if err != nil {
		return nil, 0, err
	}
	var funcImports uint32
	for i := uint32(0); i < cnt; i++ {
		modName, n, err := readName(payload[pos:])
		if err != nil {
			return nil, 0, err
		}
		pos += n
		fieldName, n, err := readName(payload[pos:])
		if err != nil {
			return nil, 0, err
		}
		pos += n
		if modName == "env" && fieldName == gasImportName {
			return nil, 0, errors.New("contract must not manually import internal metering hook")
		}
		if pos >= len(payload) {
			return nil, 0, errors.New("truncated import kind")
		}
		kind := payload[pos]
		pos++
		switch kind {
		case 0x00: // func
			_, n, err := readULEB128(payload[pos:])
			if err != nil {
				return nil, 0, err
			}
			pos += n
			funcImports++
		case 0x01: // table
			if pos >= len(payload) {
				return nil, 0, errors.New("truncated table import")
			}
			pos++ // elemtype
			n, err := skipLimits(payload[pos:])
			if err != nil {
				return nil, 0, err
			}
			pos += n
		case 0x02: // mem
			n, err := skipLimits(payload[pos:])
			if err != nil {
				return nil, 0, err
			}
			pos += n
		case 0x03: // global
			if pos+2 > len(payload) {
				return nil, 0, errors.New("truncated global import")
			}
			pos += 2
		default:
			return nil, 0, fmt.Errorf("unknown import kind %d", kind)
		}
	}

	var out []byte
	out = appendULEB128(out, cnt+1)
	_, firstLen, _ := readULEB128(payload)
	out = append(out, payload[firstLen:]...)
	out = appendGasImportEntry(out, gasTypeIdx)
	return out, funcImports, nil
}

func shiftExportFuncs(payload []byte, threshold uint32) ([]byte, error) {
	cnt, pos, err := readULEB128(payload)
	if err != nil {
		return nil, err
	}
	var out []byte
	out = appendULEB128(out, cnt)
	for i := uint32(0); i < cnt; i++ {
		name, n, err := readName(payload[pos:])
		if err != nil {
			return nil, err
		}
		pos += n
		if pos >= len(payload) {
			return nil, errors.New("truncated export")
		}
		kind := payload[pos]
		pos++
		idx, n, err := readULEB128(payload[pos:])
		if err != nil {
			return nil, err
		}
		pos += n
		if kind == 0x00 && idx >= threshold {
			idx++
		}
		out = appendName(out, name)
		out = append(out, kind)
		out = appendULEB128(out, idx)
	}
	return out, nil
}

func shiftStartFunc(payload []byte, threshold uint32) ([]byte, error) {
	idx, _, err := readULEB128(payload)
	if err != nil {
		return nil, err
	}
	if idx >= threshold {
		idx++
	}
	return appendULEB128(nil, idx), nil
}

func shiftGlobalInitFuncs(payload []byte, threshold uint32) ([]byte, error) {
	cnt, pos, err := readULEB128(payload)
	if err != nil {
		return nil, err
	}
	var out []byte
	out = appendULEB128(out, cnt)
	for i := uint32(0); i < cnt; i++ {
		if pos+2 > len(payload) {
			return nil, errors.New("truncated global")
		}
		out = append(out, payload[pos], payload[pos+1])
		pos += 2
		expr, n, err := copyAndShiftInitExpr(payload[pos:], threshold)
		if err != nil {
			return nil, err
		}
		pos += n
		out = append(out, expr...)
	}
	return out, nil
}

func shiftElementFuncs(payload []byte, threshold uint32) ([]byte, error) {
	cnt, pos, err := readULEB128(payload)
	if err != nil {
		return nil, err
	}
	var out []byte
	out = appendULEB128(out, cnt)
	for i := uint32(0); i < cnt; i++ {
		kind, n, err := readULEB128(payload[pos:])
		if err != nil {
			return nil, err
		}
		pos += n
		out = appendULEB128(out, kind)
		switch kind {
		case 0:
			expr, n, err := copyAndShiftInitExpr(payload[pos:], threshold)
			if err != nil {
				return nil, err
			}
			pos += n
			out = append(out, expr...)
			fnCnt, n, err := readULEB128(payload[pos:])
			if err != nil {
				return nil, err
			}
			pos += n
			out = appendULEB128(out, fnCnt)
			for j := uint32(0); j < fnCnt; j++ {
				fnIdx, n, err := readULEB128(payload[pos:])
				if err != nil {
					return nil, err
				}
				pos += n
				if fnIdx >= threshold {
					fnIdx++
				}
				out = appendULEB128(out, fnIdx)
			}
		default:
			return nil, fmt.Errorf("unsupported element segment kind %d in contract", kind)
		}
	}
	return out, nil
}

func copyAndShiftInitExpr(data []byte, threshold uint32) ([]byte, int, error) {
	var out []byte
	pos := 0
	for {
		if pos >= len(data) {
			return nil, 0, errors.New("unterminated init expr")
		}
		op := data[pos]
		pos++
		out = append(out, op)
		if op == 0x0b {
			return out, pos, nil
		}
		switch op {
		case 0x41: // i32.const sleb
			_, n, err := readSLEB128(data[pos:])
			if err != nil {
				return nil, 0, err
			}
			out = append(out, data[pos:pos+n]...)
			pos += n
		case 0x42: // i64.const sleb
			_, n, err := readSLEB12864(data[pos:])
			if err != nil {
				return nil, 0, err
			}
			out = append(out, data[pos:pos+n]...)
			pos += n
		case 0x43:
			if pos+4 > len(data) {
				return nil, 0, errors.New("truncated f32.const")
			}
			out = append(out, data[pos:pos+4]...)
			pos += 4
		case 0x44:
			if pos+8 > len(data) {
				return nil, 0, errors.New("truncated f64.const")
			}
			out = append(out, data[pos:pos+8]...)
			pos += 8
		case 0x23, 0xd0: // global.get / ref.null
			_, n, err := readULEB128(data[pos:])
			if err != nil {
				return nil, 0, err
			}
			out = append(out, data[pos:pos+n]...)
			pos += n
		case 0xd2: // ref.func
			fnIdx, n, err := readULEB128(data[pos:])
			if err != nil {
				return nil, 0, err
			}
			pos += n
			if fnIdx >= threshold {
				fnIdx++
			}
			out = appendULEB128(out, fnIdx)
		default:
			return nil, 0, fmt.Errorf("unsupported opcode 0x%02x in init expr", op)
		}
	}
}

func instrumentCodeSection(payload []byte, numFuncImports, gasFuncIdx uint32) ([]byte, error) {
	cnt, pos, err := readULEB128(payload)
	if err != nil {
		return nil, err
	}
	var out []byte
	out = appendULEB128(out, cnt)
	for i := uint32(0); i < cnt; i++ {
		bodyLen, n, err := readULEB128(payload[pos:])
		if err != nil {
			return nil, err
		}
		pos += n
		if pos+int(bodyLen) > len(payload) {
			return nil, errors.New("truncated function body")
		}
		body := payload[pos : pos+int(bodyLen)]
		pos += int(bodyLen)

		instBody, err := instrumentFuncBody(body, numFuncImports, gasFuncIdx)
		if err != nil {
			return nil, fmt.Errorf("func %d: %w", i, err)
		}
		out = appendULEB128(out, uint32(len(instBody))) // #nosec G115 -- bounded by MaxWASMBytes
		out = append(out, instBody...)
	}
	return out, nil
}

func instrumentFuncBody(body []byte, numFuncImports, gasFuncIdx uint32) ([]byte, error) {
	localDeclCnt, pos, err := readULEB128(body)
	if err != nil {
		return nil, err
	}
	for i := uint32(0); i < localDeclCnt; i++ {
		_, n, err := readULEB128(body[pos:])
		if err != nil {
			return nil, err
		}
		pos += n
		if pos >= len(body) {
			return nil, errors.New("truncated local type")
		}
		pos++ // valtype
	}
	localsHeader := body[:pos]
	expr := body[pos:]

	// Instrument straight-line basic blocks separated by control flow boundaries.
	type blockAcc struct {
		ops uint64
		buf []byte
	}
	var blocks []blockAcc
	cur := blockAcc{}
	flushBlock := func(forceMinOne bool) {
		cost := cur.ops
		if forceMinOne && cost == 0 {
			cost = 1
		}
		if cost > 0 {
			if cost > math.MaxInt64 {
				cost = math.MaxInt64
			}
			var prefix []byte
			prefix = append(prefix, 0x42) // i64.const
			prefix = appendSLEB128(prefix, int64(cost)) // #nosec G115 -- cost clamped to MaxInt64 above
			prefix = append(prefix, 0x10) // call
			prefix = appendULEB128(prefix, gasFuncIdx)
			cur.buf = append(prefix, cur.buf...)
		}
		blocks = append(blocks, cur)
		cur = blockAcc{}
	}

	depth := 0
	p := 0
	for p < len(expr) {
		op := expr[p]
		p++

		switch op {
		case 0x02, 0x03, 0x04: // block, loop, if
			cur.ops++
			bt, n, err := readBlockType(expr[p:])
			if err != nil {
				return nil, err
			}
			p += n
			// End previous block BEFORE entering structured block, keeping opcode + blocktype cleanly.
			cur.buf = append(cur.buf, op)
			cur.buf = append(cur.buf, bt...)
			flushBlock(false)
			depth++
			continue
		case 0x05: // else
			flushBlock(false)
			cur.buf = append(cur.buf, op)
			continue
		case 0x0b: // end
			cur.ops++
			flushBlock(false)
			cur.buf = append(cur.buf, op)
			if depth == 0 {
				blocks = append(blocks, cur)
				var out []byte
				out = append(out, localsHeader...)
				for _, b := range blocks {
					out = append(out, b.buf...)
				}
				return out, nil
			}
			depth--
			continue
		}

		cur.ops++
		cur.buf = append(cur.buf, op)

		// Copy immediates and shift any function index arguments.
		switch op {
		case 0x00, 0x01, 0x0f, 0x1a, 0x1b, 0xd1: // unreachable, nop, return, drop, select, ref.is_null
		case 0x0c, 0x0d, 0x1c, 0x20, 0x21, 0x22, 0x23, 0x24, 0x25, 0x26, 0x3f, 0x40, 0xd0:
			// single uleb128 / byte (br, br_if, local.*, global.*, table.*, mem.size/grow, ref.null)
			switch op {
			case 0x1c: // select t*
				vecLen, n, err := readULEB128(expr[p:])
				if err != nil {
					return nil, err
				}
				cur.buf = append(cur.buf, expr[p:p+n]...)
				p += n
				if p+int(vecLen) > len(expr) {
					return nil, errors.New("truncated select_t")
				}
				cur.buf = append(cur.buf, expr[p:p+int(vecLen)]...)
				p += int(vecLen)
			case 0x3f, 0x40:
				if p >= len(expr) {
					return nil, errors.New("truncated memory arg")
				}
				cur.buf = append(cur.buf, expr[p])
				p++
			default:
				_, n, err := readULEB128(expr[p:])
				if err != nil {
					return nil, err
				}
				cur.buf = append(cur.buf, expr[p:p+n]...)
				p += n
			}
		case 0x0e: // br_table: vec(labelidx) labelidx
			vecLen, n, err := readULEB128(expr[p:])
			if err != nil {
				return nil, err
			}
			cur.buf = append(cur.buf, expr[p:p+n]...)
			p += n
			for j := uint32(0); j <= vecLen; j++ {
				_, n, err := readULEB128(expr[p:])
				if err != nil {
					return nil, err
				}
				cur.buf = append(cur.buf, expr[p:p+n]...)
				p += n
			}
		case 0x10, 0x12, 0xd2: // call, return_call, ref.func
			fnIdx, n, err := readULEB128(expr[p:])
			if err != nil {
				return nil, err
			}
			p += n
			// Replace raw op append with shifted index.
			if fnIdx >= numFuncImports {
				fnIdx++
			}
			cur.buf = appendULEB128(cur.buf, fnIdx)
		case 0x11, 0x13: // call_indirect, return_call_indirect: typeidx uleb, tableidx uleb
			_, n1, err := readULEB128(expr[p:])
			if err != nil {
				return nil, err
			}
			cur.buf = append(cur.buf, expr[p:p+n1]...)
			p += n1
			_, n2, err := readULEB128(expr[p:])
			if err != nil {
				return nil, err
			}
			cur.buf = append(cur.buf, expr[p:p+n2]...)
			p += n2
		case 0x41: // i32.const
			_, n, err := readSLEB128(expr[p:])
			if err != nil {
				return nil, err
			}
			cur.buf = append(cur.buf, expr[p:p+n]...)
			p += n
		case 0x42: // i64.const
			_, n, err := readSLEB12864(expr[p:])
			if err != nil {
				return nil, err
			}
			cur.buf = append(cur.buf, expr[p:p+n]...)
			p += n
		case 0x43:
			if p+4 > len(expr) {
				return nil, errors.New("truncated f32.const")
			}
			cur.buf = append(cur.buf, expr[p:p+4]...)
			p += 4
		case 0x44:
			if p+8 > len(expr) {
				return nil, errors.New("truncated f64.const")
			}
			cur.buf = append(cur.buf, expr[p:p+8]...)
			p += 8
		case 0xfc: // misc / sign-extension / bulk memory sub-opcodes
			sub, n, err := readULEB128(expr[p:])
			if err != nil {
				return nil, err
			}
			cur.buf = append(cur.buf, expr[p:p+n]...)
			p += n
			switch sub {
			case 0, 1, 2, 3, 4, 5, 6, 7: // sat trunc
			case 8, 12, 14: // memory.init(2), table.init(2), table.copy(2)
				for k := 0; k < 2; k++ {
					_, m, err := readULEB128(expr[p:])
					if err != nil {
						return nil, err
					}
					cur.buf = append(cur.buf, expr[p:p+m]...)
					p += m
				}
			case 9, 11, 13, 15, 16, 17: // data.drop, memory.fill, elem.drop, table.grow/size/fill
				_, m, err := readULEB128(expr[p:])
				if err != nil {
					return nil, err
				}
				cur.buf = append(cur.buf, expr[p:p+m]...)
				p += m
			case 10: // memory.copy: two 0x00 bytes
				if p+2 > len(expr) {
					return nil, errors.New("truncated memory.copy")
				}
				cur.buf = append(cur.buf, expr[p], expr[p+1])
				p += 2
			default:
				return nil, fmt.Errorf("unsupported 0xfc subopcode %d", sub)
			}
		default:
			if op >= 0x28 && op <= 0x3e {
				// memarg: align uleb128, offset uleb128
				for k := 0; k < 2; k++ {
					_, m, err := readULEB128(expr[p:])
					if err != nil {
						return nil, err
					}
					cur.buf = append(cur.buf, expr[p:p+m]...)
					p += m
				}
			} else if (op >= 0x45 && op <= 0xc4) || op == 0xd3 || op == 0xd4 {
				// zero-immediate scalar arithmetic/comparison/conversion/ref ops
			} else {
				return nil, fmt.Errorf("unsupported WASM opcode 0x%02x", op)
			}
		}

		// Ensure branch instructions terminate the block so backward jumps always pay loop entry cost.
		if op == 0x0c || op == 0x0d || op == 0x0e || op == 0x0f || op == 0x00 {
			flushBlock(false)
		}
	}
	return nil, errors.New("function body missing terminating end opcode")
}

func readBlockType(data []byte) ([]byte, int, error) {
	if len(data) == 0 {
		return nil, 0, errors.New("truncated blocktype")
	}
	if data[0] == 0x40 || data[0] == 0x7f || data[0] == 0x7e || data[0] == 0x7d || data[0] == 0x7c || data[0] == 0x7b || data[0] == 0x70 || data[0] == 0x6f {
		return data[:1], 1, nil
	}
	_, n, err := readSLEB128(data)
	if err != nil {
		return nil, 0, err
	}
	return data[:n], n, nil
}

func skipLimits(data []byte) (int, error) {
	if len(data) == 0 {
		return 0, errors.New("truncated limits")
	}
	flag := data[0]
	pos := 1
	_, n, err := readULEB128(data[pos:])
	if err != nil {
		return 0, err
	}
	pos += n
	if flag&0x01 != 0 {
		_, n2, err := readULEB128(data[pos:])
		if err != nil {
			return 0, err
		}
		pos += n2
	}
	return pos, nil
}

func readName(data []byte) (string, int, error) {
	l, pos, err := readULEB128(data)
	if err != nil {
		return "", 0, err
	}
	if pos > len(data) || int64(l) > int64(len(data)-pos) {
		return "", 0, errors.New("truncated name")
	}
	return string(data[pos : pos+int(l)]), pos + int(l), nil
}

func appendName(dst []byte, s string) []byte {
	dst = appendULEB128(dst, uint32(len(s))) // #nosec G115 -- name length bounded by WASM section size
	return append(dst, s...)
}

func readULEB128(b []byte) (uint32, int, error) {
	var res uint32
	var shift uint
	for i := 0; i < len(b) && i < 5; i++ {
		bt := b[i]
		res |= uint32(bt&0x7f) << shift
		if bt&0x80 == 0 {
			return res, i + 1, nil
		}
		shift += 7
	}
	return 0, 0, errors.New("invalid uleb128")
}

func readSLEB128(b []byte) (int32, int, error) {
	var res int32
	var shift uint
	for i := 0; i < len(b) && i < 5; i++ {
		bt := b[i]
		res |= int32(bt&0x7f) << shift
		shift += 7
		if bt&0x80 == 0 {
			if shift < 32 && (bt&0x40) != 0 {
				res |= ^0 << shift
			}
			return res, i + 1, nil
		}
	}
	return 0, 0, errors.New("invalid sleb128")
}

func readSLEB12864(b []byte) (int64, int, error) {
	var res int64
	var shift uint
	for i := 0; i < len(b) && i < 10; i++ {
		bt := b[i]
		res |= int64(bt&0x7f) << shift
		shift += 7
		if bt&0x80 == 0 {
			if shift < 64 && (bt&0x40) != 0 {
				res |= -1 << shift
			}
			return res, i + 1, nil
		}
	}
	return 0, 0, errors.New("invalid sleb128_64")
}

func appendSLEB128(dst []byte, v int64) []byte {
	if v < 0 {
		v = 0
	}
	for {
		b := byte(v & 0x7f)
		v >>= 7
		lastByte := (b & 0x40) == 0
		more := (v != 0 || !lastByte) && (v != -1 || lastByte)
		if more {
			b |= 0x80
		}
		dst = append(dst, b)
		if !more {
			return dst
		}
	}
}

var _ = binary.BigEndian
