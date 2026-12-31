//! 编译校验探针：导入 WASI 的 clock_time_get 与 random_get（不在白名单），应被 Compile 拒绝（ErrImportDenied）。
//! 构建：rustc --target wasm32-wasip1 -O --crate-type cdylib -C strip=symbols -o import-clock.wasm src/import-clock.rs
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
    fn clock_time_get(id: i32, precision: i64, time: *mut u64) -> i32;
    fn random_get(buf: *mut u8, buf_len: i32) -> i32;
}

#[no_mangle]
pub extern "C" fn invoke(_pointer: i32, _length: i32) -> i64 {
    let mut time: u64 = 0;
    let mut random: [u8; 8] = [0; 8];
    unsafe {
        clock_time_get(0, 1, &mut time);
        random_get(random.as_mut_ptr(), 8);
    }
    (time + random[0] as u64) as i64
}
