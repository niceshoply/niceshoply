//! 实例隔离探针：guest 全局计数器每次调用自增并返回 {"ok":true,"output":{"count":N}}。
//! 每次调用都是全新实例，因此每次返回的 count 都应为 1（验证 guest 全局状态/内存不跨调用残留）。
//! 构建：rustc --target wasm32-wasip1 -O --crate-type cdylib -C strip=symbols -o counter.wasm src/counter.rs
#![no_std]

#[panic_handler]
fn panic(_: &core::panic::PanicInfo) -> ! {
    loop {}
}

static mut INPUT_BUF: [u8; 1024] = [0; 1024];
static mut COUNTER: u32 = 0;
static mut OUTPUT_BUF: [u8; 96] = [0; 96];

#[no_mangle]
pub extern "C" fn alloc(size: i32) -> i32 {
    if size <= 0 || size as usize > 1024 {
        return 0;
    }
    core::ptr::addr_of_mut!(INPUT_BUF) as i32
}

#[no_mangle]
pub extern "C" fn dealloc(_pointer: i32, _size: i32) {}

fn write_u32(buf: &mut [u8], mut value: u32) -> usize {
    if value == 0 {
        buf[0] = b'0';
        return 1;
    }
    let mut digits = [0u8; 10];
    let mut count = 0;
    while value > 0 {
        digits[count] = b'0' + (value % 10) as u8;
        value /= 10;
        count += 1;
    }
    for i in 0..count {
        buf[i] = digits[count - 1 - i];
    }
    count
}

#[no_mangle]
pub extern "C" fn invoke(_pointer: i32, _length: i32) -> i64 {
    let count = unsafe {
        COUNTER += 1;
        COUNTER
    };
    let prefix = b"{\"ok\":true,\"output\":{\"count\":";
    let suffix = b"}}";
    let out = unsafe { &mut *core::ptr::addr_of_mut!(OUTPUT_BUF) };
    let mut length = 0usize;
    for &byte in prefix {
        out[length] = byte;
        length += 1;
    }
    length += write_u32(&mut out[length..], count);
    for &byte in suffix {
        out[length] = byte;
        length += 1;
    }
    let pointer = out.as_ptr() as u32 as u64;
    ((pointer << 32) | length as u64) as i64
}
