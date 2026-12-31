//! 编译校验探针：导入 WASI 的 path_open（宿主不提供文件系统/preopen），应被 Compile 拒绝（ErrImportDenied）。
//! 构建：rustc --target wasm32-wasip1 -O --crate-type cdylib -C strip=symbols -o import-path-open.wasm src/import-path-open.rs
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

#[link(wasm_import_module = "wasi_snapshot_preview1")]
extern "C" {
    fn path_open(
        fd: i32,
        dirflags: i32,
        path_ptr: i32,
        path_len: i32,
        oflags: i32,
        rights_base: i64,
        rights_inheriting: i64,
        fdflags: i32,
        opened_fd_ptr: i32,
    ) -> i32;
}

#[no_mangle]
pub extern "C" fn invoke(_pointer: i32, _length: i32) -> i64 {
    let mut opened: i32 = 0;
    let opened_ptr = &mut opened as *mut i32 as i32;
    unsafe { path_open(3, 0, 0, 0, 0, 0, 0, 0, opened_ptr) as i64 }
}
