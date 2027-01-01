//! Build script for the odooclaw-tinyasr sidecar.
//!
//! The tinyasr library (dkaraush/tinyasr, pinned commit) is built separately
//! as a staticlib and linked statically:
//!
//!   cargo build --release --features std,c-api   # in the tinyasr checkout
//!   TINYASR_LIB_DIR=<tinyasr>/target/release cargo build --release
//!
//! TINYASR_LIB_DIR must point at the directory holding libtinyasr.a.

use std::env;
use std::path::PathBuf;

fn main() {
    let lib_dir = match env::var("TINYASR_LIB_DIR") {
        Ok(dir) if !dir.trim().is_empty() => PathBuf::from(dir.trim()),
        _ => panic!(
            "TINYASR_LIB_DIR must point to the directory containing libtinyasr.a \
             (build tinyasr first: cargo build --release --features std,c-api)"
        ),
    };

    let lib = lib_dir.join("libtinyasr.a");
    if !lib.exists() {
        panic!(
            "{} not found: build tinyasr with --features std,c-api first",
            lib.display()
        );
    }

    println!("cargo:rustc-link-search=native={}", lib_dir.display());
    println!("cargo:rustc-link-lib=static=tinyasr");
    println!("cargo:rerun-if-env-changed=TINYASR_LIB_DIR");
}