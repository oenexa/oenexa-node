package vm

import (
	"errors"
	"fmt"
)

var errNonDeterministicWASM = errors.New("non-deterministic floating-point or vector instruction/type is forbidden in ONX contracts")

func isNonDeterministicValType(vt byte) bool {
	return vt == 0x7d || vt == 0x7c || vt == 0x7b // f32, f64, v128
}

func isFloatingPointOpcode(op byte) bool {
	if op == 0x2a || op == 0x2b || op == 0x38 || op == 0x39 || op == 0x43 || op == 0x44 {
		return true
	}
	return (op >= 0x5b && op <= 0x66) || (op >= 0x8b && op <= 0xa6) || (op >= 0xb2 && op <= 0xbf)
}

func validateTypeSectionDeterminism(payload []byte) error {
	cnt, pos, err := readULEB128(payload)
	if err != nil {
		return err
	}
	for i := uint32(0); i < cnt; i++ {
		if pos >= len(payload) || payload[pos] != 0x60 {
			return errors.New("unsupported type entry")
		}
		pos++
		pLen, n, err := readULEB128(payload[pos:])
		if err != nil {
			return err
		}
		pos += n
		if pos+int(pLen) > len(payload) {
			return errors.New("truncated param types")
		}
		for _, vt := range payload[pos : pos+int(pLen)] {
			if isNonDeterministicValType(vt) {
				return errNonDeterministicWASM
			}
		}
		pos += int(pLen)
		rLen, n, err := readULEB128(payload[pos:])
		if err != nil {
			return err
		}
		pos += n
		if pos+int(rLen) > len(payload) {
			return errors.New("truncated result types")
		}
		for _, vt := range payload[pos : pos+int(rLen)] {
			if isNonDeterministicValType(vt) {
				return errNonDeterministicWASM
			}
		}
		pos += int(rLen)
	}
	return nil
}

func skipAndValidateImportEntry(payload []byte, pos int) (newPos int, isFunc bool, modName, fieldName string, err error) {
	modName, n, err := readName(payload[pos:])
	if err != nil {
		return 0, false, "", "", err
	}
	pos += n
	fieldName, n, err = readName(payload[pos:])
	if err != nil {
		return 0, false, "", "", err
	}
	pos += n
	if pos >= len(payload) {
		return 0, false, "", "", errors.New("truncated import kind")
	}
	kind := payload[pos]
	pos++
	switch kind {
	case 0x00:
		_, n, err := readULEB128(payload[pos:])
		if err != nil {
			return 0, false, "", "", err
		}
		return pos + n, true, modName, fieldName, nil
	case 0x01:
		if pos >= len(payload) {
			return 0, false, "", "", errors.New("truncated table import")
		}
		pos++
		n, err := skipLimits(payload[pos:])
		if err != nil {
			return 0, false, "", "", err
		}
		return pos + n, false, modName, fieldName, nil
	case 0x02:
		n, err := skipLimits(payload[pos:])
		if err != nil {
			return 0, false, "", "", err
		}
		return pos + n, false, modName, fieldName, nil
	case 0x03:
		if pos+2 > len(payload) {
			return 0, false, "", "", errors.New("truncated global import")
		}
		if isNonDeterministicValType(payload[pos]) {
			return 0, false, "", "", errNonDeterministicWASM
		}
		return pos + 2, false, modName, fieldName, nil
	default:
		return 0, false, "", "", fmt.Errorf("unknown import kind %d", kind)
	}
}

func validateImportSectionDeterminism(payload []byte) error {
	cnt, pos, err := readULEB128(payload)
	if err != nil {
		return err
	}
	for i := uint32(0); i < cnt; i++ {
		nextPos, _, _, _, err := skipAndValidateImportEntry(payload, pos)
		if err != nil {
			return err
		}
		pos = nextPos
	}
	return nil
}

func validateGlobalSectionDeterminism(payload []byte) error {
	_, err := shiftGlobalInitFuncs(payload, ^uint32(0))
	return err
}
