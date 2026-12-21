package vm

import (
	"errors"
)

func readBlockType(data []byte) ([]byte, int, error) {
	if len(data) == 0 {
		return nil, 0, errors.New("truncated blocktype")
	}
	if data[0] == 0x40 || data[0] == 0x7f || data[0] == 0x7e || data[0] == 0x7d || data[0] == 0x7c || data[0] == 0x7b || data[0] == 0x70 || data[0] == 0x6f {
		return data[:1], 1, nil
	}
	n, err := skipSLEB128(data, 5)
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

func skipSLEB128(b []byte, maxBytes int) (int, error) {
	for i := 0; i < len(b) && i < maxBytes; i++ {
		if b[i]&0x80 == 0 {
			return i + 1, nil
		}
	}
	return 0, errors.New("invalid sleb128")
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
