//! odooclaw-tinyasr — TinyASR speech-to-text sidecar for OdooClaw (NRA-6983).
//!
//! Links libtinyasr.a (dkaraush/tinyasr @ 82df8aa, Apache-2.0) statically and
//! exposes a small CLI used by the whisper-stt MCP skill:
//!
//!   odooclaw-tinyasr [options] [INPUT|-]
//!
//! INPUT is any audio format ffmpeg understands (.ogg, .opus, .mp3, .wav,
//! .m4a, .webm, ...); "-" or no INPUT reads stdin. Audio is converted to
//! 16 kHz mono float32 with ffmpeg and streamed into the recognizer. Output
//! is plain text (default) or a single JSON object with words and timestamps.
//!
//! Model files are NOT shipped in the image: the installer downloads them to
//! the models directory (see scripts/install_doodba.sh and friends).

use serde_json::{json, Value};
use std::ffi::{CStr, CString};
use std::fs;
use std::io::Read;
use std::os::raw::{c_char, c_int};
use std::path::{Path, PathBuf};
use std::process::{Child, Command, Stdio};

// ---------------------------------------------------------------------------
// FFI declarations — mirror include/tinyasr.h at dkaraush/tinyasr@82df8aaa
// ---------------------------------------------------------------------------

#[repr(C)]
pub struct TinyAsrModels {
    _private: [u8; 0],
}

#[repr(C)]
pub struct TinyAsrFile {
    _private: [u8; 0],
}

extern "C" {
    fn tinyasr_version() -> u32;
    fn tinyasr_load_file(
        asr_path: *const c_char,
        vad_path: *const c_char,
        err: *mut c_char,
        err_len: usize,
    ) -> *mut TinyAsrModels;
    /// Returns 1 on success and 0 on failure — the opposite of the usual
    /// POSIX convention. Callers MUST compare against 1.
    fn tinyasr_set_para_file(
        models: *mut TinyAsrModels,
        para_path: *const c_char,
        err: *mut c_char,
        err_len: usize,
    ) -> c_int;
    fn tinyasr_free(models: *mut TinyAsrModels);
    fn tinyasr_set_threads(models: *mut TinyAsrModels, threads: u32);
    fn tinyasr_lang_count(models: *const TinyAsrModels) -> u32;
    fn tinyasr_lang(models: *const TinyAsrModels, i: u32) -> *const c_char;
    fn tinyasr_file_new(
        models: *const TinyAsrModels,
        lang: *const c_char,
        beam: u32,
        err: *mut c_char,
        err_len: usize,
    ) -> *mut TinyAsrFile;
    fn tinyasr_file_push(file: *mut TinyAsrFile, pcm: *const f32, n: usize);
    fn tinyasr_file_finish(file: *mut TinyAsrFile);
    /// Returns a JSON array of {"text","start","end"} words (with optional
    /// "join": true tokens when the paragraph model is loaded), or NULL.
    fn tinyasr_file_next(file: *mut TinyAsrFile) -> *const c_char;
    fn tinyasr_file_free(file: *mut TinyAsrFile);
}

const ERR_BUF: usize = 512;
/// Speech model pack shipped by the installer (languages en/es/it/pt).
const MODEL_PACK: &str = "en-es-it-pt.tzf";
/// Voice activity detection model (always required).
const VAD_MODEL: &str = "silero_vad.onnx";
/// Paragraph formatting model (optional).
const PARA_MODEL: &str = "tinypar.tpar";
const REQUIRED_FILES: [&str; 2] = [MODEL_PACK, VAD_MODEL];
/// Deterministic models-directory resolution order (spec NRA-6983).
const MODELS_DIR_CANDIDATES: [&str; 3] = [
    "/models/tinyasr", // Doodba/Docker: ./odooclaw/models mounted read-only
    "/opt/odooclaw/tinyasr", // native installs (install-local-ai.sh)
    "~/.odooclaw/models/tinyasr", // per-user installs (setup-local.sh)
];
const DEFAULT_LANG: &str = "es";
/// PCM samples per push to the recognizer (3 s at 16 kHz).
const CHUNK_SAMPLES: usize = 16000 * 3;

// ---------------------------------------------------------------------------
// Pure logic (unit-tested below)
// ---------------------------------------------------------------------------

#[derive(Debug, Clone, PartialEq)]
struct Word {
    text: String,
    start: f64,
    end: f64,
    /// tinypar line-break/punctuation tokens carry join=true: they are
    /// concatenated without a leading space.
    join: bool,
}

/// Parse one JSON block returned by tinyasr_file_next into words.
fn parse_words(block: &str) -> Result<Vec<Word>, String> {
    let value: Value = serde_json::from_str(block)
        .map_err(|e| format!("invalid word JSON from tinyasr: {e}"))?;
    let array = value
        .as_array()
        .ok_or("tinyasr word block is not a JSON array")?;
    let mut words = Vec::with_capacity(array.len());
    for item in array {
        let text = item
            .get("text")
            .and_then(Value::as_str)
            .ok_or("word without text")?;
        let start = item
            .get("start")
            .and_then(Value::as_f64)
            .ok_or("word without start")?;
        let end = item
            .get("end")
            .and_then(Value::as_f64)
            .ok_or("word without end")?;
        let join = item.get("join").and_then(Value::as_bool).unwrap_or(false);
        words.push(Word { text: text.to_string(), start, end, join });
    }
    Ok(words)
}

/// Assemble the transcript from word tokens.
///
/// Rules (spec NRA-6983): tokens with join=true are concatenated verbatim
/// (no leading space); no space is inserted right after a newline token;
/// regular words are separated by a single space.
fn assemble_text(words: &[Word]) -> String {
    let mut out = String::new();
    for word in words {
        if word.join || out.is_empty() || out.ends_with('\n') {
            out.push_str(&word.text);
        } else {
            out.push(' ');
            out.push_str(&word.text);
        }
    }
    out
}

/// True for unexpanded "${VAR}" values: the MCP manager copies config env
/// literally, so such a value must never be used as a path.
fn is_placeholder(value: &str) -> bool {
    value.starts_with("${") && value.ends_with('}')
}

fn expand_user(path: &str, home: Option<&Path>) -> PathBuf {
    if path == "~" {
        return home.map(PathBuf::from).unwrap_or_else(|| PathBuf::from(path));
    }
    if let Some(rest) = path.strip_prefix("~/") {
        if let Some(home) = home {
            return home.join(rest);
        }
    }
    PathBuf::from(path)
}

/// Resolve the models directory: --models-dir flag > TINYASR_MODELS_DIR env
/// (when set, non-empty and not a "${...}" placeholder) > first existing
/// candidate > last candidate (the user-level default, even if absent).
fn resolve_models_dir(
    flag: Option<&str>,
    env_raw: Option<&str>,
    candidates: &[&str],
    home: Option<&Path>,
) -> PathBuf {
    if let Some(flag) = flag.map(str::trim).filter(|v| !v.is_empty()) {
        return expand_user(flag, home);
    }
    if let Some(env) = env_raw.map(str::trim).filter(|v| !v.is_empty() && !is_placeholder(v)) {
        return expand_user(env, home);
    }
    for candidate in candidates {
        let path = expand_user(candidate, home);
        if path.is_dir() {
            return path;
        }
    }
    expand_user(candidates[candidates.len() - 1], home)
}

/// The required model files must exist and be non-empty in `dir`.
fn validate_models_dir(dir: &Path) -> Result<(), String> {
    let mut missing = Vec::new();
    for name in REQUIRED_FILES {
        match fs::metadata(dir.join(name)) {
            Ok(meta) if meta.is_file() && meta.len() > 0 => {}
            _ => missing.push(name),
        }
    }
    if missing.is_empty() {
        Ok(())
    } else {
        Err(format!(
            "missing or empty required model files in {}: {}",
            dir.display(),
            missing.join(", ")
        ))
    }
}

/// Path of the optional paragraph model, when present and non-empty.
fn para_model_path(dir: &Path) -> Option<PathBuf> {
    let path = dir.join(PARA_MODEL);
    match fs::metadata(&path) {
        Ok(meta) if meta.is_file() && meta.len() > 0 => Some(path),
        _ => None,
    }
}

/// Thread count: --threads flag > TINYASR_THREADS env > min(available, 4),
/// always at least 1.
fn resolve_threads(flag: Option<u32>, env_raw: Option<&str>, available_parallelism: usize) -> u32 {
    if let Some(n) = flag.filter(|n| *n >= 1) {
        return n;
    }
    if let Some(env) = env_raw.map(str::trim).filter(|v| !v.is_empty()) {
        if let Ok(n) = env.parse::<u32>() {
            if n >= 1 {
                return n;
            }
        }
    }
    let default = available_parallelism.min(4).max(1);
    u32::try_from(default).unwrap_or(1)
}

#[derive(Debug, Default, PartialEq)]
struct Args {
    /// None or "-" -> stdin; otherwise an audio file path.
    input: Option<String>,
    models_dir: Option<String>,
    lang: Option<String>,
    threads: Option<u32>,
    /// "text" (default) or "json".
    format: Option<String>,
    check: bool,
    /// --help / -h seen: print usage and exit 0, short-circuiting everything.
    help: bool,
}

/// Usage text printed by --help / -h (exit 0).
fn usage() -> String {
    "\
odooclaw-tinyasr — local speech-to-text sidecar (OdooClaw)

Usage:
  odooclaw-tinyasr [options] <audio-file | ->   transcribe a file or stdin
  odooclaw-tinyasr --check [--models-dir DIR]   verify engine + models, transcribe nothing

Options:
  --models-dir DIR    Models directory holding en-es-it-pt.tzf + silero_vad.onnx
                      (+ optional tinypar.tpar). Resolution order: this flag,
                      then $TINYASR_MODELS_DIR, /models/tinyasr,
                      /opt/odooclaw/tinyasr, ~/.odooclaw/models/tinyasr.
  --lang CODE         Recognition language — exactly one code (default: es;
                      env TINYASR_LANG). tinyasr never guesses the language.
  --threads N         Worker threads (default: min(cpu, 4); env TINYASR_THREADS).
  --format FMT        Output format: text (default) or json. The json form
                      includes per-word start/end timestamps.
  --check             Verify the engine and the models and print a summary;
                      transcribe nothing.
  -h, --help          Print this help and exit 0.

Audio is converted with ffmpeg to 16 kHz mono f32le, so any format ffmpeg
reads works (ogg, opus, mp3, wav, m4a, webm, ...).

Exit codes: 0 success, 1 runtime error, 2 usage error.
"
    .to_string()
}

fn next_value(argv: &[String], index: &mut usize, flag: &str) -> Result<String, String> {
    *index += 1;
    argv.get(*index).cloned().ok_or_else(|| format!("{flag} requires a value"))
}

fn set_input(args: &mut Args, value: &str) -> Result<(), String> {
    if args.input.is_some() {
        return Err("more than one input given (use a file path or stdin, not both)".into());
    }
    args.input = Some(value.to_string());
    Ok(())
}

fn parse_threads(value: &str) -> Result<u32, String> {
    let n: u32 = value
        .trim()
        .parse()
        .map_err(|_| format!("invalid value for --threads: '{value}'"))?;
    if n < 1 {
        return Err("--threads must be >= 1".into());
    }
    Ok(n)
}

fn parse_format(value: &str) -> Result<String, String> {
    match value.trim() {
        "text" | "json" => Ok(value.trim().to_string()),
        other => Err(format!("invalid --format '{other}' (expected text or json)")),
    }
}

/// tinyasr takes exactly one language code per recognition; it never guesses.
fn validate_lang(lang: &str) -> Result<(), String> {
    let lang = lang.trim();
    if lang.is_empty() {
        return Err("empty language code".into());
    }
    if lang.contains(',') {
        return Err(format!(
            "language must be exactly one code, got '{lang}' (tinyasr never guesses the language)"
        ));
    }
    Ok(())
}

fn parse_args(argv: &[String]) -> Result<Args, String> {
    let mut args = Args::default();
    let mut i = 0usize;
    while i < argv.len() {
        let arg = argv[i].clone();
        if arg == "--help" || arg == "-h" {
            // Help short-circuits: no other flag is validated, usage + rc 0.
            args.help = true;
            return Ok(args);
        }
        if let Some(value) = arg.strip_prefix("--models-dir=") {
            args.models_dir = Some(value.to_string());
        } else if arg == "--models-dir" {
            args.models_dir = Some(next_value(argv, &mut i, "--models-dir")?);
        } else if let Some(value) = arg.strip_prefix("--lang=") {
            args.lang = Some(value.to_string());
        } else if arg == "--lang" {
            args.lang = Some(next_value(argv, &mut i, "--lang")?);
        } else if let Some(value) = arg.strip_prefix("--threads=") {
            args.threads = Some(parse_threads(&value)?);
        } else if arg == "--threads" {
            let value = next_value(argv, &mut i, "--threads")?;
            args.threads = Some(parse_threads(&value)?);
        } else if let Some(value) = arg.strip_prefix("--format=") {
            args.format = Some(parse_format(&value)?);
        } else if arg == "--format" {
            let value = next_value(argv, &mut i, "--format")?;
            args.format = Some(parse_format(&value)?);
        } else if let Some(value) = arg.strip_prefix("--input=") {
            set_input(&mut args, value)?;
        } else if arg == "--input" {
            let value = next_value(argv, &mut i, "--input")?;
            set_input(&mut args, &value)?;
        } else if arg == "--check" {
            args.check = true;
        } else if arg == "-" {
            set_input(&mut args, "-")?;
        } else if arg.starts_with('-') {
            return Err(format!("unknown option: {arg}"));
        } else {
            set_input(&mut args, &arg)?;
        }
        i += 1;
    }
    if let Some(lang) = args.lang.as_deref() {
        validate_lang(lang)?;
    }
    Ok(args)
}

/// Build the --format json payload (single line, properly escaped).
fn build_json_output(words: &[Word], lang: &str, version: u32) -> String {
    let words_json: Vec<Value> = words
        .iter()
        .map(|w| json!({"text": w.text, "start": w.start, "end": w.end}))
        .collect();
    json!({
        "text": assemble_text(words),
        "language": lang,
        "words": words_json,
        "tinyasr_version": version,
    })
    .to_string()
}

fn buffer_to_string(buf: &[c_char]) -> String {
    let bytes: Vec<u8> = buf.iter().map(|&c| c as u8).collect();
    let end = bytes.iter().position(|&b| b == 0).unwrap_or(bytes.len());
    String::from_utf8_lossy(&bytes[..end]).into_owned()
}

fn cstring(value: &str) -> CString {
    CString::new(value).unwrap_or_default()
}

// ---------------------------------------------------------------------------
// Runtime (ffmpeg + libtinyasr; exercised end-to-end by the gate scripts)
// ---------------------------------------------------------------------------

struct LoadedModels {
    ptr: *mut TinyAsrModels,
    version: u32,
    languages: Vec<String>,
    para_loaded: bool,
}

impl Drop for LoadedModels {
    fn drop(&mut self) {
        if !self.ptr.is_null() {
            unsafe { tinyasr_free(self.ptr) }
        }
    }
}

fn load_models(dir: &Path, threads: u32) -> Result<LoadedModels, String> {
    let asr_path = cstring(&dir.join(MODEL_PACK).to_string_lossy());
    let vad_path = cstring(&dir.join(VAD_MODEL).to_string_lossy());
    let mut err = [0 as c_char; ERR_BUF];
    unsafe {
        let models =
            tinyasr_load_file(asr_path.as_ptr(), vad_path.as_ptr(), err.as_mut_ptr(), ERR_BUF);
        if models.is_null() {
            return Err(format!(
                "could not load models from {}: {}",
                dir.display(),
                buffer_to_string(&err)
            ));
        }
        tinyasr_set_threads(models, threads);

        let mut languages = Vec::new();
        let count = tinyasr_lang_count(models);
        for i in 0..count {
            let lang = tinyasr_lang(models, i);
            if !lang.is_null() {
                languages.push(CStr::from_ptr(lang).to_string_lossy().into_owned());
            }
        }

        let mut para_loaded = false;
        match para_model_path(dir) {
            Some(para) => {
                let para_path = cstring(&para.to_string_lossy());
                let mut perr = [0 as c_char; ERR_BUF];
                // tinyasr_set_para_file returns 1 on success and 0 on failure
                // (the opposite of the usual POSIX convention).
                let rc = tinyasr_set_para_file(models, para_path.as_ptr(), perr.as_mut_ptr(), ERR_BUF);
                if rc == 1 {
                    para_loaded = true;
                } else {
                    eprintln!(
                        "odooclaw-tinyasr: warning: paragraph model not loaded ({}) - continuing without paragraph formatting",
                        buffer_to_string(&perr)
                    );
                }
            }
            None => {
                eprintln!(
                    "odooclaw-tinyasr: warning: {PARA_MODEL} not found - continuing without paragraph formatting"
                );
            }
        }

        Ok(LoadedModels { ptr: models, version: tinyasr_version(), languages, para_loaded })
    }
}

/// Decode any ffmpeg-supported audio to 16 kHz mono float32 on stdout.
fn spawn_ffmpeg(input: Option<&str>) -> Result<Child, String> {
    let mut cmd = Command::new("ffmpeg");
    cmd.args(["-hide_banner", "-loglevel", "error"]);
    let from_stdin = matches!(input, None | Some("-"));
    if from_stdin {
        cmd.args(["-i", "pipe:0"]).stdin(Stdio::inherit());
    } else {
        cmd.arg("-i").arg(input.unwrap());
    }
    cmd.args(["-f", "f32le", "-ac", "1", "-ar", "16000", "-"])
        .stdout(Stdio::piped())
        // loglevel=error keeps stderr tiny; it is only read after the run.
        .stderr(Stdio::piped());
    cmd.spawn().map_err(|e| format!("could not start ffmpeg (is it installed?): {e}"))
}

/// Best-effort cleanup of an ffmpeg child on error paths: kill it if still
/// running, then wait() so the PID is reaped. Prevents both an orphan (the
/// child outliving the sidecar) and a zombie (NRA-6987 security observation).
/// Idempotent: calling it after a successful wait() is harmless.
fn reap_child(child: &mut Child) {
    let _ = child.kill();
    let _ = child.wait();
}

fn transcribe(models: *mut TinyAsrModels, lang: &str, input: Option<&str>) -> Result<Vec<Word>, String> {
    let lang_c = cstring(lang);
    let mut err = [0 as c_char; ERR_BUF];
    unsafe {
        let file = tinyasr_file_new(models, lang_c.as_ptr(), 0, err.as_mut_ptr(), ERR_BUF);
        if file.is_null() {
            return Err(format!(
                "cannot start transcription in '{lang}': {}",
                buffer_to_string(&err)
            ));
        }
        let result = transcribe_inner(file, input);
        tinyasr_file_free(file);
        result
    }
}

fn transcribe_inner(file: *mut TinyAsrFile, input: Option<&str>) -> Result<Vec<Word>, String> {
    let mut child = spawn_ffmpeg(input)?;
    let result = decode_and_recognize(file, &mut child);
    if result.is_err() {
        // Error path: make sure ffmpeg is killed and reaped so it neither
        // outlives the sidecar (orphan) nor lingers as a zombie. On success
        // decode_and_recognize already waited for it; reap_child is idempotent.
        reap_child(&mut child);
    }
    result
}

fn decode_and_recognize(file: *mut TinyAsrFile, child: &mut Child) -> Result<Vec<Word>, String> {
    let mut pcm = child.stdout.take().ok_or("ffmpeg produced no stdout")?;
    let mut words = Vec::new();

    // Stream the decoded PCM into the recognizer in ~3 s chunks. The carry
    // holds a partial sample (< 4 bytes) across reads; an f32le stream from
    // ffmpeg is always a whole number of samples, so it stays empty at EOF.
    let mut carry: Vec<u8> = Vec::new();
    loop {
        let mut buf = vec![0u8; CHUNK_SAMPLES * 4];
        buf[..carry.len()].copy_from_slice(&carry);
        let mut filled = carry.len();
        let mut eof = false;
        while filled < buf.len() {
            match pcm.read(&mut buf[filled..]) {
                Ok(0) => {
                    eof = true;
                    break;
                }
                Ok(n) => filled += n,
                Err(e) => return Err(format!("error reading ffmpeg output: {e}")),
            }
        }
        let whole = filled / 4 * 4;
        carry = buf[whole..filled].to_vec();
        let samples: Vec<f32> = buf[..whole]
            .chunks_exact(4)
            .map(|b| f32::from_le_bytes([b[0], b[1], b[2], b[3]]))
            .collect();
        if !samples.is_empty() {
            unsafe { tinyasr_file_push(file, samples.as_ptr(), samples.len()) };
        }
        if eof {
            break;
        }
    }

    unsafe { tinyasr_file_finish(file) };
    loop {
        let block = unsafe { tinyasr_file_next(file) };
        if block.is_null() {
            break;
        }
        let text = unsafe { CStr::from_ptr(block) }.to_string_lossy().into_owned();
        words.extend(parse_words(&text)?);
    }

    let status = child.wait().map_err(|e| format!("ffmpeg wait error: {e}"))?;
    if !status.success() {
        let mut stderr_text = String::new();
        if let Some(mut se) = child.stderr.take() {
            let _ = se.read_to_string(&mut stderr_text);
        }
        return Err(format!("ffmpeg failed ({status}): {}", stderr_text.trim()));
    }
    Ok(words)
}

fn run(args: Args) -> Result<(), String> {
    let home = std::env::var_os("HOME").map(PathBuf::from);
    let home_ref = home.as_deref();

    let dir = resolve_models_dir(
        args.models_dir.as_deref(),
        std::env::var("TINYASR_MODELS_DIR").ok().as_deref(),
        &MODELS_DIR_CANDIDATES,
        home_ref,
    );
    validate_models_dir(&dir)?;

    let lang_env = std::env::var("TINYASR_LANG").ok();
    let lang = args
        .lang
        .as_deref()
        .map(str::trim)
        .filter(|v| !v.is_empty() && !is_placeholder(v))
        .or_else(|| {
            lang_env
                .as_deref()
                .map(str::trim)
                .filter(|v| !v.is_empty() && !is_placeholder(v))
        })
        .unwrap_or(DEFAULT_LANG);
    validate_lang(lang)?;

    let threads = resolve_threads(
        args.threads,
        std::env::var("TINYASR_THREADS").ok().as_deref(),
        std::thread::available_parallelism().map(|n| n.get()).unwrap_or(1),
    );

    let format = args.format.unwrap_or_else(|| "text".to_string());
    let loaded = load_models(&dir, threads)?;

    if args.check {
        println!("odooclaw-tinyasr: OK");
        println!("  library version : {}", loaded.version);
        println!("  models dir      : {}", dir.display());
        println!("  languages       : {}", loaded.languages.join(", "));
        println!(
            "  paragraph model : {}",
            if loaded.para_loaded { "loaded" } else { "not loaded (optional)" }
        );
        println!("  threads         : {threads}");
        return Ok(());
    }

    let words = transcribe(loaded.ptr, lang, args.input.as_deref())?;
    match format.as_str() {
        "json" => println!("{}", build_json_output(&words, lang, loaded.version)),
        _ => println!("{}", assemble_text(&words)),
    }
    Ok(())
}

fn main() {
    let argv: Vec<String> = std::env::args().skip(1).collect();
    let args = match parse_args(&argv) {
        Ok(args) => args,
        Err(err) => {
            eprintln!("odooclaw-tinyasr: {err}");
            std::process::exit(2);
        }
    };
    if args.help {
        print!("{}", usage());
        return; // rc 0
    }
    if let Err(err) = run(args) {
        eprintln!("odooclaw-tinyasr: {err}");
        std::process::exit(1);
    }
}

// ---------------------------------------------------------------------------
// Unit tests (spec NRA-6983 test plan, item 1)
// ---------------------------------------------------------------------------

#[cfg(test)]
mod tests {
    use super::*;

    fn word(text: &str, join: bool) -> Word {
        Word { text: text.to_string(), start: 0.0, end: 0.1, join }
    }

    fn tmp_dir(name: &str) -> PathBuf {
        let dir = std::env::temp_dir().join(format!("odooclaw-tinyasr-test-{}-{}", std::process::id(), name));
        let _ = fs::remove_dir_all(&dir);
        fs::create_dir_all(&dir).unwrap();
        dir
    }

    // --- text assembly -----------------------------------------------------

    #[test]
    fn assemble_separates_regular_words_with_a_space() {
        let words = vec![word("Hola,", false), word("mundo", false)];
        assert_eq!(assemble_text(&words), "Hola, mundo");
    }

    #[test]
    fn assemble_appends_join_tokens_verbatim() {
        // tinypar-style: punctuation glued to the previous word via join=true.
        let words = vec![word("Hola", false), word(",", true), word("mundo", false)];
        assert_eq!(assemble_text(&words), "Hola, mundo");
    }

    #[test]
    fn assemble_newline_tokens_do_not_add_spaces_around_them() {
        let words = vec![
            word("primera", false),
            word("\n", true),
            word("segunda", false),
            word("\n\n", true),
            word("tercera", false),
        ];
        assert_eq!(assemble_text(&words), "primera\nsegunda\n\ntercera");
    }

    #[test]
    fn assemble_no_space_right_after_a_newline() {
        let words = vec![word("\n\n", true), word("Arranca", false)];
        assert_eq!(assemble_text(&words), "\n\nArranca");
    }

    #[test]
    fn assemble_empty_word_list_is_empty_text() {
        assert_eq!(assemble_text(&[]), "");
    }

    // --- word JSON parsing -------------------------------------------------

    #[test]
    fn parse_words_reads_text_and_timestamps() {
        let block = r#"[{"text":"Hola,","start":0.52,"end":0.9},{"text":"mundo","start":0.9,"end":1.4}]"#;
        let words = parse_words(block).unwrap();
        assert_eq!(words.len(), 2);
        assert_eq!(words[0], Word { text: "Hola,".into(), start: 0.52, end: 0.9, join: false });
        assert_eq!(words[1], Word { text: "mundo".into(), start: 0.9, end: 1.4, join: false });
    }

    #[test]
    fn parse_words_reads_the_join_flag() {
        let block = r#"[{"text":"\n","start":1.0,"end":1.0,"join":true}]"#;
        let words = parse_words(block).unwrap();
        assert_eq!(words.len(), 1);
        assert!(words[0].join);
        assert_eq!(words[0].text, "\n");
    }

    #[test]
    fn parse_words_rejects_malformed_blocks() {
        assert!(parse_words("not json").is_err());
        assert!(parse_words(r#"{"text":"x"}"#).is_err()); // not an array
        assert!(parse_words(r#"[{"start":0.1,"end":0.2}]"#).is_err()); // no text
        assert!(parse_words(r#"[{"text":"x","start":0.1}]"#).is_err()); // no end
    }

    // --- models directory resolution ---------------------------------------

    #[test]
    fn resolve_models_dir_flag_wins_over_everything() {
        let got = resolve_models_dir(Some("/flag/dir"), Some("/env/dir"), &["/cand/one"], None);
        assert_eq!(got, PathBuf::from("/flag/dir"));
    }

    #[test]
    fn resolve_models_dir_env_beats_candidates() {
        let got = resolve_models_dir(None, Some("/env/dir"), &["/cand/one"], None);
        assert_eq!(got, PathBuf::from("/env/dir"));
    }

    #[test]
    fn resolve_models_dir_ignores_placeholder_env() {
        // "${TINYASR_MODELS_DIR}" reaches the process literally (the MCP
        // manager does not expand variables): it must be treated as unset.
        let existing = tmp_dir("placeholder-candidate");
        let got = resolve_models_dir(
            None,
            Some("${TINYASR_MODELS_DIR}"),
            &[existing.to_str().unwrap(), "/definitely/absent"],
            None,
        );
        assert_eq!(got, existing);
    }

    #[test]
    fn resolve_models_dir_picks_the_first_existing_candidate() {
        let first = tmp_dir("cand-first");
        let second = tmp_dir("cand-second");
        let got = resolve_models_dir(
            None,
            None,
            &["/definitely/absent", first.to_str().unwrap(), second.to_str().unwrap()],
            None,
        );
        assert_eq!(got, first);
    }

    #[test]
    fn resolve_models_dir_falls_back_to_the_user_default() {
        // Mirrors the production candidate list: when no directory exists,
        // the last candidate (~/.odooclaw/models/tinyasr) is returned even
        // though it is absent, so error messages name a real path.
        let home = PathBuf::from("/home/tester");
        let got = resolve_models_dir(
            None,
            None,
            &["/definitely/absent", "/opt/also-absent", "~/.odooclaw/models/tinyasr"],
            Some(&home),
        );
        assert_eq!(got, PathBuf::from("/home/tester/.odooclaw/models/tinyasr"));
    }

    #[test]
    fn expand_user_resolves_tilde_with_the_injected_home() {
        let home = PathBuf::from("/home/tester");
        assert_eq!(
            expand_user("~/.odooclaw/models/tinyasr", Some(&home)),
            PathBuf::from("/home/tester/.odooclaw/models/tinyasr")
        );
        assert_eq!(expand_user("/abs/path", Some(&home)), PathBuf::from("/abs/path"));
    }

    #[test]
    fn validate_models_dir_requires_both_files_non_empty() {
        let dir = tmp_dir("validate-ok");
        fs::write(dir.join(MODEL_PACK), b"model").unwrap();
        fs::write(dir.join(VAD_MODEL), b"vad").unwrap();
        assert!(validate_models_dir(&dir).is_ok());

        fs::remove_file(dir.join(VAD_MODEL)).unwrap();
        let err = validate_models_dir(&dir).unwrap_err();
        assert!(err.contains(VAD_MODEL), "error must name the missing file: {err}");

        // A zero-byte file counts as missing.
        fs::write(dir.join(VAD_MODEL), b"").unwrap();
        assert!(validate_models_dir(&dir).is_err());
    }

    #[test]
    fn para_model_path_is_optional_and_must_be_non_empty() {
        let dir = tmp_dir("para");
        assert_eq!(para_model_path(&dir), None);
        fs::write(dir.join(PARA_MODEL), b"para").unwrap();
        assert_eq!(para_model_path(&dir), Some(dir.join(PARA_MODEL)));
        fs::write(dir.join(PARA_MODEL), b"").unwrap();
        assert_eq!(para_model_path(&dir), None);
    }

    // --- threads ------------------------------------------------------------

    #[test]
    fn resolve_threads_precedence_and_floor() {
        assert_eq!(resolve_threads(Some(2), Some("7"), 8), 2);
        assert_eq!(resolve_threads(None, Some("3"), 8), 3);
        assert_eq!(resolve_threads(None, Some("not-a-number"), 8), 4); // min(8, 4)
        assert_eq!(resolve_threads(None, None, 2), 2); // min(2, 4)
        assert_eq!(resolve_threads(None, None, 0), 1); // floor of 1
        assert_eq!(resolve_threads(Some(0), None, 8), 4); // flag 0 invalid -> default
    }

    // --- argument parsing ---------------------------------------------------

    #[test]
    fn parse_args_reads_flags_and_positional_input() {
        let argv: Vec<String> = ["--models-dir", "/m", "--lang", "es", "--threads", "3",
            "--format", "json", "voice.ogg"].iter().map(|s| s.to_string()).collect();
        let args = parse_args(&argv).unwrap();
        assert_eq!(args.input.as_deref(), Some("voice.ogg"));
        assert_eq!(args.models_dir.as_deref(), Some("/m"));
        assert_eq!(args.lang.as_deref(), Some("es"));
        assert_eq!(args.threads, Some(3));
        assert_eq!(args.format.as_deref(), Some("json"));
        assert!(!args.check);
    }

    #[test]
    fn parse_args_reads_eq_form_and_check_and_dash_input() {
        let argv: Vec<String> = ["--models-dir=/m", "--check", "-"].iter().map(|s| s.to_string()).collect();
        let args = parse_args(&argv).unwrap();
        assert_eq!(args.models_dir.as_deref(), Some("/m"));
        assert!(args.check);
        assert_eq!(args.input.as_deref(), Some("-"));
    }

    #[test]
    fn parse_args_no_input_means_stdin() {
        let args = parse_args(&[]).unwrap();
        assert_eq!(args.input, None);
    }

    #[test]
    fn parse_args_rejects_bad_input() {
        let argv: Vec<String> = ["--nope"].iter().map(|s| s.to_string()).collect();
        assert!(parse_args(&argv).is_err()); // unknown option

        let argv: Vec<String> = ["--lang"].iter().map(|s| s.to_string()).collect();
        assert!(parse_args(&argv).is_err()); // missing value

        let argv: Vec<String> = ["--format", "xml"].iter().map(|s| s.to_string()).collect();
        assert!(parse_args(&argv).is_err()); // bad format

        let argv: Vec<String> = ["a.ogg", "b.ogg"].iter().map(|s| s.to_string()).collect();
        assert!(parse_args(&argv).is_err()); // two inputs

        let argv: Vec<String> = ["--lang", "en,es"].iter().map(|s| s.to_string()).collect();
        assert!(parse_args(&argv).is_err()); // language list: tinyasr takes exactly one
    }

    // --- --help / -h (review round 2, NRA-6986 finding 4) ---------------------

    #[test]
    fn parse_args_help_flags_are_accepted() {
        for flag in ["--help", "-h"] {
            let argv: Vec<String> = [flag].iter().map(|s| s.to_string()).collect();
            let args = parse_args(&argv).expect("help must parse (usage + rc 0)");
            assert!(args.help, "{flag} must set help");
        }
    }

    #[test]
    fn parse_args_help_short_circuits_invalid_options() {
        // --help wins over anything else on the command line: even a bogus
        // --format must not turn help into a usage error.
        let argv: Vec<String> = ["--help", "--format", "xml"]
            .iter()
            .map(|s| s.to_string())
            .collect();
        let args = parse_args(&argv).expect("--help must short-circuit validation");
        assert!(args.help);
    }

    #[test]
    fn usage_text_documents_every_flag() {
        let usage = usage();
        for needle in ["--models-dir", "--lang", "--threads", "--format", "--check", "--help"] {
            assert!(usage.contains(needle), "usage text is missing {needle}");
        }
    }

    // --- ffmpeg child cleanup (security review NRA-6987, non-blocking) -------

    #[test]
    fn reap_child_kills_and_reaps_a_running_child() {
        // On error paths the ffmpeg child must not be left running (orphan
        // outliving the sidecar) or unreaped (zombie). reap_child kills AND
        // waits, so afterwards the PID is gone. Linux-only assertion (/proc);
        // both the CI runner and the build image are Linux.
        let mut child = Command::new("sleep")
            .arg("30")
            .stdout(Stdio::null())
            .spawn()
            .expect("could not spawn sleep for the reap test");
        let pid = child.id();
        assert!(
            std::path::Path::new(&format!("/proc/{pid}")).exists(),
            "sleep must be running before reap (pid {pid})"
        );
        reap_child(&mut child);
        assert!(
            !std::path::Path::new(&format!("/proc/{pid}")).exists(),
            "reap_child must kill the child so its PID is gone (pid {pid})"
        );
    }

    // --- JSON output ---------------------------------------------------------

    #[test]
    fn build_json_output_shape_and_escaping() {
        let words = vec![
            Word { text: "Hola, \"mundo\"".into(), start: 0.0, end: 0.5, join: false },
            Word { text: "con\nsalto".into(), start: 0.5, end: 1.0, join: false },
        ];
        let out = build_json_output(&words, "es", 10);
        let parsed: Value = serde_json::from_str(&out).expect("valid JSON");
        assert_eq!(parsed["language"], "es");
        assert_eq!(parsed["tinyasr_version"], 10);
        assert_eq!(parsed["text"], "Hola, \"mundo\" con\nsalto");
        assert_eq!(parsed["words"][0]["text"], "Hola, \"mundo\"");
        assert_eq!(parsed["words"][0]["start"], 0.0);
        assert_eq!(parsed["words"][1]["end"], 1.0);
    }

    #[test]
    fn build_json_output_empty_transcript() {
        let out = build_json_output(&[], "es", 10);
        let parsed: Value = serde_json::from_str(&out).expect("valid JSON");
        assert_eq!(parsed["text"], "");
        assert_eq!(parsed["words"].as_array().unwrap().len(), 0);
    }

    // --- placeholder detection -----------------------------------------------

    #[test]
    fn is_placeholder_detects_unexpanded_variables() {
        assert!(is_placeholder("${TINYASR_MODELS_DIR}"));
        assert!(!is_placeholder("/models/tinyasr"));
        assert!(!is_placeholder("$HOME/x"));
    }

    // --- c-string helpers ------------------------------------------------------

    #[test]
    fn buffer_to_string_stops_at_the_nul() {
        let mut buf = [0 as c_char; 16];
        for (i, b) in b"hello".iter().enumerate() {
            buf[i] = *b as c_char;
        }
        assert_eq!(buffer_to_string(&buf), "hello");
    }

    #[test]
    fn cstring_roundtrip() {
        assert_eq!(cstring("es").to_str().unwrap(), "es");
    }
}