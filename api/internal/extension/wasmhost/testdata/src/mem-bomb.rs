//! 沙箱测试探针：invoke 循环 memory.grow 直到触达 memoryMb 上限（wazero v1.12 按 WASM 规范返回 -1），
//! 随后执行 unreachable 表示内存耗尽，用于验证 ErrMemoryLimit。
//! 构建：rustc --target wasm32-wasip1 -O --crate-type cdylib -C strip=symbols -o mem-bomb.wasm src/mem-bomb.rs
#![no_std]

#[panic_handler]
fn panic(_: &core::panic::PanicInfo) -> ! {
    loop {}
}

static mut INPUT_BUF: [u8; 1024] = [0; 1024];

#[no_mangle]
pub extern "C" fn alloc(size: i32) -> i32 {
    if size <= 0 || size as usize > 1024 {
        return 0;
    }
    core::ptr::addr_of_mut!(INPUT_BUF) as i32
}

#[no_mangle]
pub extern "C" fn dealloc(_pointer: i32, _size: i32) {}

#[no_mangle]
pub extern "C" fn invoke(_pointer: i32, _length: i32) -> i64 {
    loop {
        let previous = core::arch::wasm32::memory_grow(0, 1);
        if previous == usize::MAX {
            break;
        }
    }
    core::arch::wasm32::unreachable()
}
