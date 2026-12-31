package wasmhost

import (
	"encoding/binary"
	"errors"
	"fmt"
)

// 本文件实现最小 WASM 二进制 import section 解析，用于在 Compile 阶段枚举并拒绝白名单外的
// 任何导入（wazero v1.12 的 CompiledModule 只暴露导入函数与导入内存，无法枚举导入表/全局，
// 因此直接解析 import section 保证白名单覆盖全部导入种类）。

type wasmImportKind byte

const (
	wasmImportFunc   wasmImportKind = 0
	wasmImportTable  wasmImportKind = 1
	wasmImportMemory wasmImportKind = 2
	wasmImportGlobal wasmImportKind = 3
	wasmImportTag    wasmImportKind = 4
)

// wasmImport 是 import section 中的一条导入项。
type wasmImport struct {
	Module string
	Name   string
	Kind   wasmImportKind
}

// parseWasmImports 解析 .wasm 二进制的 import section；无 import section 时返回 nil。
// 调用前模块已经过 wazero 校验，这里仍做完整边界检查以避免任何 panic。
func parseWasmImports(binaryBytes []byte) ([]wasmImport, error) {
	if len(binaryBytes) < 8 ||
		binaryBytes[0] != 0x00 || binaryBytes[1] != 0x61 || binaryBytes[2] != 0x73 || binaryBytes[3] != 0x6d {
		return nil, errors.New("not a wasm binary (bad magic)")
	}
	if version := binary.LittleEndian.Uint32(binaryBytes[4:8]); version != 1 {
		return nil, fmt.Errorf("unsupported wasm binary version %d", version)
	}
	pos := 8
	for pos < len(binaryBytes) {
		sectionID := binaryBytes[pos]
		pos++
		size, n, err := readU32LEB(binaryBytes[pos:])
		if err != nil {
			return nil, fmt.Errorf("section %d size: %w", sectionID, err)
		}
		pos += n
		if uint64(pos)+uint64(size) > uint64(len(binaryBytes)) {
			return nil, fmt.Errorf("section %d overflows binary", sectionID)
		}
		section := binaryBytes[pos : pos+int(size)]
		pos += int(size)
		if sectionID != 2 {
			continue
		}
		return parseImportSection(section)
	}
	return nil, nil
}

func parseImportSection(section []byte) ([]wasmImport, error) {
	count, n, err := readU32LEB(section)
	if err != nil {
		return nil, fmt.Errorf("import count: %w", err)
	}
	pos := n
	imports := make([]wasmImport, 0, count)
	for i := uint32(0); i < count; i++ {
		module, read, err := readWasmName(section[pos:])
		if err != nil {
			return nil, fmt.Errorf("import[%d] module: %w", i, err)
		}
		pos += read
		name, read, err := readWasmName(section[pos:])
		if err != nil {
			return nil, fmt.Errorf("import[%d] name: %w", i, err)
		}
		pos += read
		if pos >= len(section) {
			return nil, fmt.Errorf("import[%d] missing kind", i)
		}
		kindByte := section[pos]
		pos++
		var kind wasmImportKind
		switch kindByte {
		case 0x00: // func: typeidx
			kind = wasmImportFunc
			_, read, err := readU32LEB(section[pos:])
			if err != nil {
				return nil, fmt.Errorf("import[%d] func typeidx: %w", i, err)
			}
			pos += read
		case 0x01: // table: reftype + limits
			kind = wasmImportTable
			if pos >= len(section) {
				return nil, fmt.Errorf("import[%d] table reftype out of bounds", i)
			}
			pos++
			read, err := skipWasmLimits(section[pos:])
			if err != nil {
				return nil, fmt.Errorf("import[%d] table limits: %w", i, err)
			}
			pos += read
		case 0x02: // memory: limits
			kind = wasmImportMemory
			read, err := skipWasmLimits(section[pos:])
			if err != nil {
				return nil, fmt.Errorf("import[%d] memory limits: %w", i, err)
			}
			pos += read
		case 0x03: // global: valtype + mutability
			kind = wasmImportGlobal
			if pos+2 > len(section) {
				return nil, fmt.Errorf("import[%d] global type out of bounds", i)
			}
			pos += 2
		case 0x04: // tag: attribute + typeidx
			kind = wasmImportTag
			if pos >= len(section) {
				return nil, fmt.Errorf("import[%d] tag attribute out of bounds", i)
			}
			pos++
			_, read, err := readU32LEB(section[pos:])
			if err != nil {
				return nil, fmt.Errorf("import[%d] tag typeidx: %w", i, err)
			}
			pos += read
		default:
			return nil, fmt.Errorf("import[%d] unknown kind 0x%02x", i, kindByte)
		}
		imports = append(imports, wasmImport{Module: module, Name: name, Kind: kind})
	}
	return imports, nil
}

func readU32LEB(b []byte) (uint32, int, error) {
	var result uint32
	var shift uint
	for i := 0; i < 5; i++ {
		if i >= len(b) {
			return 0, 0, errors.New("unexpected end of LEB128")
		}
		byteValue := b[i]
		result |= uint32(byteValue&0x7f) << shift
		if byteValue&0x80 == 0 {
			return result, i + 1, nil
		}
		shift += 7
	}
	return 0, 0, errors.New("LEB128 exceeds 5 bytes")
}

func readWasmName(b []byte) (string, int, error) {
	length, n, err := readU32LEB(b)
	if err != nil {
		return "", 0, err
	}
	if uint64(n)+uint64(length) > uint64(len(b)) {
		return "", 0, errors.New("name overflows section")
	}
	return string(b[n : n+int(length)]), n + int(length), nil
}

// skipWasmLimits 跳过 limits 编码（flags + min [+ max]），返回消耗字节数。
func skipWasmLimits(b []byte) (int, error) {
	if len(b) == 0 {
		return 0, errors.New("missing limits flags")
	}
	flags := b[0]
	pos := 1
	_, n, err := readU32LEB(b[pos:])
	if err != nil {
		return 0, err
	}
	pos += n
	if flags&0x01 != 0 {
		_, n, err := readU32LEB(b[pos:])
		if err != nil {
			return 0, err
		}
		pos += n
	}
	return pos, nil
}
