package vm

import (
	"errors"
	"fmt"
	"math"
)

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
		if isNonDeterministicValType(body[pos]) {
			return nil, errNonDeterministicWASM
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
			prefix = append(prefix, 0x42)               // i64.const
			prefix = appendSLEB128(prefix, int64(cost)) // #nosec G115 -- cost clamped to MaxInt64 above
			prefix = append(prefix, 0x10)               // call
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
			if len(bt) == 1 && isNonDeterministicValType(bt[0]) {
				return nil, errNonDeterministicWASM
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
			if len(blocks) > 0 {
				blocks[len(blocks)-1].buf = append(blocks[len(blocks)-1].buf, op)
			}
			continue
		case 0x0b: // end
			cur.ops++
			cur.buf = append(cur.buf, op)
			flushBlock(false)
			if depth == 0 {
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
		case 0x43, 0x44: // f32.const, f64.const
			return nil, errNonDeterministicWASM
		case 0xfc: // misc / sign-extension / bulk memory sub-opcodes
			sub, n, err := readULEB128(expr[p:])
			if err != nil {
				return nil, err
			}
			cur.buf = append(cur.buf, expr[p:p+n]...)
			p += n
			switch sub {
			case 0, 1, 2, 3, 4, 5, 6, 7: // sat trunc (float-to-int)
				return nil, errNonDeterministicWASM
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
			if isFloatingPointOpcode(op) {
				return nil, errNonDeterministicWASM
			}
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
