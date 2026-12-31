//! 沙箱测试探针：invoke 进入无限循环，用于验证墙钟超时（ErrTimeout）。
//! 构建：rustc --target wasm32-wasip1 -O --crate-type cdylib -C strip=symbols -o loop.wasm src/loop.rs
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
        core::hint::spin_loop();
    }
}
