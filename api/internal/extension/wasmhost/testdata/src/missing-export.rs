//! 编译校验探针：缺少 invoke 导出，应被 Compile 拒绝（ErrInvalidModule）。
//! 构建：rustc --target wasm32-wasip1 -O --crate-type cdylib -C strip=symbols -o missing-export.wasm src/missing-export.rs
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
