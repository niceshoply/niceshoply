//! 沙箱测试探针：使用 std 读取环境变量与参数，验证宿主桩不暴露任何环境变量/参数（std::env::var("PATH") 为空）。
//! 构建：rustc --target wasm32-wasip1 -O --crate-type cdylib -C strip=symbols -o env-probe.wasm src/env-probe.rs
use std::env;
use std::io::Write;

#[no_mangle]
pub extern "C" fn alloc(size: i32) -> i32 {
    if size <= 0 {
        return 0;
    }
    let mut buffer = vec![0u8; size as usize];
    let pointer = buffer.as_mut_ptr();
    std::mem::forget(buffer);
    pointer as i32
}

/// # Safety
/// The host must pass a pointer and size previously returned by alloc.
#[no_mangle]
pub unsafe extern "C" fn dealloc(pointer: i32, size: i32) {
    if pointer != 0 && size > 0 {
        drop(Vec::from_raw_parts(
            pointer as *mut u8,
            size as usize,
            size as usize,
        ));
    }
}

#[no_mangle]
pub extern "C" fn invoke(_pointer: i32, _length: i32) -> i64 {
    // 触发一次 fd_write：宿主桩应丢弃输出且返回成功（不触碰真实终端）。
    let write_ok = std::io::stdout().write_all(b"probe-stdout-must-be-discarded").is_ok();
    let has_path = env::var("PATH").is_ok();
    let env_count = env::vars().count();
    let arg_count = env::args().count();
    let json = format!(
        "{{\"ok\":true,\"output\":{{\"hasPath\":{},\"envCount\":{},\"argCount\":{},\"writeOk\":{}}}}}",
        has_path, env_count, arg_count, write_ok
    );
    let mut bytes = json.into_bytes();
    let length = bytes.len() as u32;
    let pointer = bytes.as_mut_ptr() as u32;
    std::mem::forget(bytes);
    (((pointer as u64) << 32) | length as u64) as i64
}
