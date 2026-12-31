//! 内存耗尽探针：alloc 始终返回空指针（0），应被宿主判定为 ErrMemoryLimit。
//! 构建：rustc --target wasm32-wasip1 -O --crate-type cdylib -C strip=symbols -o alloc-fail.wasm src/alloc-fail.rs
#![no_std]

#[panic_handler]
fn panic(_: &core::panic::PanicInfo) -> ! {
    loop {}
}

#[no_mangle]
pub extern "C" fn alloc(_size: i32) -> i32 {
    0
}

#[no_mangle]
pub extern "C" fn dealloc(_pointer: i32, _size: i32) {}

#[no_mangle]
pub extern "C" fn invoke(_pointer: i32, _length: i32) -> i64 {
    0
}
