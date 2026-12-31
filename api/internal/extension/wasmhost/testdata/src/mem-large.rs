//! 沙箱测试探针：声明 32 页（2 MiB）初始内存，超过 memoryMb=1（16 页）的每调用上限，用于验证 ErrMemoryLimit。
//! 构建：rustc --target wasm32-wasip1 -O --crate-type cdylib -C strip=symbols -C link-arg=--initial-memory=2097152 -o mem-large.wasm src/mem-large.rs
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
    core::arch::wasm32::unreachable()
}
