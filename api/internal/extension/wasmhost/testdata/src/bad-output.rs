//! 输出校验探针：invoke 返回非 JSON 文本 "not-json"，应被宿主判定为 ErrInvalidOutput。
//! 构建：rustc --target wasm32-wasip1 -O --crate-type cdylib -C strip=symbols -o bad-output.wasm src/bad-output.rs
#![no_std]

#[panic_handler]
fn panic(_: &core::panic::PanicInfo) -> ! {
    loop {}
}

static mut INPUT_BUF: [u8; 1024] = [0; 1024];
static BAD_OUTPUT: [u8; 8] = *b"not-json";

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
    let pointer = BAD_OUTPUT.as_ptr() as u32 as u64;
    let length = BAD_OUTPUT.len() as u64;
    ((pointer << 32) | length) as i64
}
