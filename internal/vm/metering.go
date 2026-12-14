package vm

import (
	"bytes"
	"errors"
	"fmt"
)

const gasImportName = "__onxc_gas"

type wasmSection struct {
	id      byte
	payload []byte
}

// InstrumentGas parses a valid WASM binary, rejects non-deterministic floating-point/SIMD
// types and instructions, and injects deterministic basic-block gas calls to `env.__onxc_gas(i64)`.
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

	// Always validate Type, Import, and Global sections for non-deterministic types/ops even if Code is empty.
	for i := range sections {
		switch sections[i].id {
		case 1:
			if err := validateTypeSectionDeterminism(sections[i].payload); err != nil {
				return nil, fmt.Errorf("type section: %w", err)
			}
		case 2:
			if err := validateImportSectionDeterminism(sections[i].payload); err != nil {
				return nil, fmt.Errorf("import section: %w", err)
			}
		case 6:
			if err := validateGlobalSectionDeterminism(sections[i].payload); err != nil {
				return nil, fmt.Errorf("global section: %w", err)
			}
		}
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
		nextPos, isFunc, modName, fieldName, err := skipAndValidateImportEntry(payload, pos)
		if err != nil {
			return nil, 0, err
		}
		if modName == "env" && fieldName == gasImportName {
			return nil, 0, errors.New("contract must not manually import internal metering hook")
		}
		if isFunc {
			funcImports++
		}
		pos = nextPos
	}

	var out []byte
	out = appendULEB128(out, cnt+1)
	_, firstLen, _ := readULEB128(payload)
	out = append(out, payload[firstLen:]...)
	out = appendGasImportEntry(out, gasTypeIdx)
	return out, funcImports, nil
}
