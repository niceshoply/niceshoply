//! 输出校验探针：invoke 返回越界输出指针（ptr=0x7ffffff0, len=16），应被宿主判定为 ErrInvalidOutput。
//! 构建：rustc --target wasm32-wasip1 -O --crate-type cdylib -C strip=symbols -o bad-pointer.wasm src/bad-pointer.rs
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
    const BAD_POINTER: u64 = 0x7fff_fff0;
    const BAD_LENGTH: u64 = 16;
    ((BAD_POINTER << 32) | BAD_LENGTH) as i64
}
