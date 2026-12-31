package wasmhost

// 极简 WASM 二进制构造器：用于构造 wazero 可编译、但缺少 memory 导出或声明内存超过宿主上限的
// 测试模块（Rust 工具链默认总会导出 memory，无法直接产出这两类夹具）。

func encodeTestU32LEB(value uint32) []byte {
	var out []byte
	for {
		b := byte(value & 0x7f)
		value >>= 7
		if value != 0 {
			b |= 0x80
		}
		out = append(out, b)
		if value == 0 {
			return out
		}
	}
}

func testWasmSection(id byte, content []byte) []byte {
	out := []byte{id}
	out = append(out, encodeTestU32LEB(uint32(len(content)))...)
	return append(out, content...)
}

func testWasmName(name string) []byte {
	out := encodeTestU32LEB(uint32(len(name)))
	return append(out, []byte(name)...)
}

// buildTestWasm 构造一个导出 alloc/dealloc/invoke（签名符合 ABI v0.1）的最小模块。
// withMemory=true 时附带并导出 minPages 页的线性内存；false 时不声明/不导出 memory（用于测试缺 memory 导出）。
func buildTestWasm(withMemory bool, minPages uint32) []byte {
	out := []byte{0x00, 0x61, 0x73, 0x6d, 0x01, 0x00, 0x00, 0x00}

	// type section: 0: (i32)->(i32)；1: (i32,i32)->()；2: (i32,i32)->(i64)
	types := []byte{
		3,
		0x60, 0x01, 0x7f, 0x01, 0x7f,
		0x60, 0x02, 0x7f, 0x7f, 0x00,
		0x60, 0x02, 0x7f, 0x7f, 0x01, 0x7e,
	}
	out = append(out, testWasmSection(1, types)...)

	// function section: 3 个函数分别使用 type 0/1/2
	out = append(out, testWasmSection(3, []byte{3, 0, 1, 2})...)

	if withMemory {
		mem := append([]byte{1, 0x00}, encodeTestU32LEB(minPages)...)
		out = append(out, testWasmSection(5, mem)...)
	}

	// export section
	var exports []byte
	var count byte
	if withMemory {
		exports = append(exports, testWasmName("memory")...)
		exports = append(exports, 0x02, 0x00)
		count++
	}
	exports = append(exports, testWasmName("alloc")...)
	exports = append(exports, 0x00, 0x00)
	exports = append(exports, testWasmName("dealloc")...)
	exports = append(exports, 0x00, 0x01)
	exports = append(exports, testWasmName("invoke")...)
	exports = append(exports, 0x00, 0x02)
	count += 3
	out = append(out, testWasmSection(7, append([]byte{count}, exports...))...)

	// code section：alloc 返回 0；dealloc 空；invoke 返回 i64 0
	bodies := [][]byte{
		{0x00, 0x41, 0x00, 0x0b},
		{0x00, 0x0b},
		{0x00, 0x42, 0x00, 0x0b},
	}
	code := []byte{3}
	for _, body := range bodies {
		code = append(code, encodeTestU32LEB(uint32(len(body)))...)
		code = append(code, body...)
	}
	out = append(out, testWasmSection(10, code)...)
	return out
}
