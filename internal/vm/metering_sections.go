package vm

import (
	"errors"
	"fmt"
)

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
