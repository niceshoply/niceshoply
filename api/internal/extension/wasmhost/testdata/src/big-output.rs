//! 沙箱测试探针：invoke 返回 70000 字节（> 64 KiB 上限）的输出区域，用于验证 ErrOutputTooLarge。
//! 构建：rustc --target wasm32-wasip1 -O --crate-type cdylib -C strip=symbols -o big-output.wasm src/big-output.rs
#![no_std]

#[panic_handler]
fn panic(_: &core::panic::PanicInfo) -> ! {
    loop {}
}

static mut INPUT_BUF: [u8; 1024] = [0; 1024];
static BIG_OUTPUT: [u8; 70000] = [b'x'; 70000];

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
    let pointer = BIG_OUTPUT.as_ptr() as u32 as u64;
    let length = BIG_OUTPUT.len() as u64;
    ((pointer << 32) | length) as i64
}
