//! 编译校验探针：导入未知模块 env.missing，应被 Compile 拒绝（ErrImportDenied）。
//! 构建：rustc --target wasm32-wasip1 -O --crate-type cdylib -C strip=symbols -o import-env-missing.wasm src/import-env-missing.rs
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

#[link(wasm_import_module = "env")]
extern "C" {
    fn missing() -> i32;
}

#[no_mangle]
pub extern "C" fn invoke(_pointer: i32, _length: i32) -> i64 {
    unsafe { missing() as i64 }
}
