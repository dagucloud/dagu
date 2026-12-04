// Spike D3 probe: job membership, breakaway, Explorer relaunch, AF_UNIX client.
use std::io::{Read, Write};
use std::mem::{size_of, ManuallyDrop};
use std::path::{Path, PathBuf};
use std::{env, fs, thread, time::Duration};

use windows::core::{Interface, BOOL, BSTR, PCWSTR, PWSTR};
use windows::Win32::Foundation::CloseHandle;
use windows::Win32::System::Com::{
    CoCreateInstance, CoInitializeEx, IDispatch, IServiceProvider, CLSCTX_LOCAL_SERVER,
    COINIT_APARTMENTTHREADED,
};
use windows::Win32::System::JobObjects::{
    AssignProcessToJobObject, CreateJobObjectW, IsProcessInJob,
    JobObjectBasicAccountingInformation, JobObjectExtendedLimitInformation,
    QueryInformationJobObject, SetInformationJobObject, JOBOBJECT_BASIC_ACCOUNTING_INFORMATION,
    JOBOBJECT_EXTENDED_LIMIT_INFORMATION, JOB_OBJECT_LIMIT_KILL_ON_JOB_CLOSE,
};
use windows::Win32::System::RemoteDesktop::ProcessIdToSessionId;
use windows::Win32::System::Threading::{
    CreateProcessW, GetCurrentProcess, GetCurrentProcessId, GetPriorityClass,
    CREATE_BREAKAWAY_FROM_JOB, CREATE_NO_WINDOW, PROCESS_CREATION_FLAGS, PROCESS_INFORMATION,
    STARTUPINFOW,
};
use windows::Win32::System::Variant::{VARIANT, VT_BSTR, VT_I4};
use windows::Win32::System::WindowsProgramming::GetUserNameW;
use windows::Win32::UI::Shell::{
    IShellBrowser, IShellDispatch2, IShellFolderViewDual, IShellView, IShellWindows,
    IsUserAnAdmin, ShellWindows, CSIDL_DESKTOP, SID_STopLevelBrowser, SVGIO_BACKGROUND,
    SWC_DESKTOP, SWFO_NEEDDISPATCH,
};

fn main() {
    let args: Vec<String> = env::args().collect();
    let cmd = args.get(1).map(String::as_str).unwrap_or("");
    match cmd {
        "host" => host(Path::new(&args[2])),
        "host-strict" => {
            // Simulates a task job that refuses breakaway.
            let dir = Path::new(&args[2]);
            log(dir, "host", &format!("strict_job={}", enter_strict_job()));
            host(dir)
        }
        "child" => child(Path::new(&args[2]), &args[3]),
        "job" => println!("{}", identity()),
        "uds-get" => std::process::exit(uds_get(&args[2])),
        _ => {
            eprintln!("usage: d3probe host|child|job|uds-get");
            std::process::exit(2);
        }
    }
}

fn log(dir: &Path, name: &str, line: &str) {
    let _ = fs::create_dir_all(dir);
    let mut f = fs::OpenOptions::new()
        .create(true)
        .append(true)
        .open(dir.join(format!("{name}.log")))
        .expect("open log");
    let _ = writeln!(f, "{line}");
    println!("{name}: {line}");
}

// identity reports the process, its session, its rights, and the job it is in.
fn identity() -> String {
    unsafe {
        let pid = GetCurrentProcessId();
        let mut session = 0u32;
        let _ = ProcessIdToSessionId(pid, &mut session);
        let admin = IsUserAnAdmin().as_bool();
        let priority = GetPriorityClass(GetCurrentProcess());
        let mut buf = [0u16; 256];
        let mut len = buf.len() as u32;
        let user = match GetUserNameW(Some(PWSTR(buf.as_mut_ptr())), &mut len) {
            Ok(()) => String::from_utf16_lossy(&buf[..len.saturating_sub(1) as usize]),
            Err(e) => format!("err:{e}"),
        };
        format!(
            "pid={pid} user={user} session={session} elevated_admin={admin} priority_class=0x{priority:x} {}",
            job_report()
        )
    }
}

fn job_report() -> String {
    unsafe {
        let mut in_job = BOOL(0);
        if let Err(e) = IsProcessInJob(GetCurrentProcess(), None, &mut in_job) {
            return format!("in_job=err:{e}");
        }
        if !in_job.as_bool() {
            return "in_job=false".into();
        }
        let mut limits: JOBOBJECT_EXTENDED_LIMIT_INFORMATION = std::mem::zeroed();
        let limits_res = QueryInformationJobObject(
            None,
            JobObjectExtendedLimitInformation,
            &mut limits as *mut _ as *mut _,
            size_of::<JOBOBJECT_EXTENDED_LIMIT_INFORMATION>() as u32,
            None,
        );
        let mut acct: JOBOBJECT_BASIC_ACCOUNTING_INFORMATION = std::mem::zeroed();
        let acct_res = QueryInformationJobObject(
            None,
            JobObjectBasicAccountingInformation,
            &mut acct as *mut _ as *mut _,
            size_of::<JOBOBJECT_BASIC_ACCOUNTING_INFORMATION>() as u32,
            None,
        );
        let flags = limits.BasicLimitInformation.LimitFlags.0;
        format!(
            "in_job=true limits={} limit_flags=0x{flags:x} breakaway_ok={} silent_breakaway_ok={} kill_on_job_close={} active_processes={}",
            limits_res.map(|_| "ok".to_string()).unwrap_or_else(|e| format!("err:{e}")),
            flags & 0x800 != 0,
            flags & 0x1000 != 0,
            flags & 0x2000 != 0,
            acct_res
                .map(|_| acct.ActiveProcesses.to_string())
                .unwrap_or_else(|e| format!("err:{e}")),
        )
    }
}

// enter_strict_job puts this process in a new job that does not allow
// breakaway, nested under any job it is already in.
fn enter_strict_job() -> String {
    unsafe {
        let job = match CreateJobObjectW(None, PCWSTR::null()) {
            Ok(j) => j,
            Err(e) => return format!("err:create:{e}"),
        };
        let mut info: JOBOBJECT_EXTENDED_LIMIT_INFORMATION = std::mem::zeroed();
        info.BasicLimitInformation.LimitFlags = JOB_OBJECT_LIMIT_KILL_ON_JOB_CLOSE;
        if let Err(e) = SetInformationJobObject(
            job,
            JobObjectExtendedLimitInformation,
            &info as *const _ as *const _,
            size_of::<JOBOBJECT_EXTENDED_LIMIT_INFORMATION>() as u32,
        ) {
            return format!("err:set:{e}");
        }
        match AssignProcessToJobObject(job, GetCurrentProcess()) {
            Ok(()) => "ok".into(),
            Err(e) => format!("err:assign:{e}"),
        }
    }
}

fn exe() -> PathBuf {
    env::current_exe().expect("current exe")
}

// host plays the task's action: it reports its job, starts one child with
// CREATE_BREAKAWAY_FROM_JOB, one without as a control, and one through
// Explorer, then stays alive so the task stays running.
fn host(dir: &Path) {
    log(dir, "host", &identity());
    let exe = exe();
    let base = format!("\"{}\" child \"{}\"", exe.display(), dir.display());

    let r = spawn(&format!("{base} breakaway"), CREATE_BREAKAWAY_FROM_JOB | CREATE_NO_WINDOW);
    log(dir, "host", &format!("spawn_breakaway={r}"));
    let r = spawn(&format!("{base} inside"), CREATE_NO_WINDOW);
    log(dir, "host", &format!("spawn_inside={r}"));
    let r = unsafe { shell_execute_via_explorer(&exe, &format!("child \"{}\" explorer", dir.display())) };
    log(
        dir,
        "host",
        &format!("spawn_explorer={}", r.map(|_| "ok".to_string()).unwrap_or_else(|e| format!("err:{e}"))),
    );
    thread::sleep(Duration::from_secs(1800));
}

fn child(dir: &Path, name: &str) {
    log(dir, name, &identity());
    thread::sleep(Duration::from_secs(1800));
}

fn spawn(cmdline: &str, flags: PROCESS_CREATION_FLAGS) -> String {
    let mut cmd: Vec<u16> = cmdline.encode_utf16().chain(Some(0)).collect();
    let si = STARTUPINFOW {
        cb: size_of::<STARTUPINFOW>() as u32,
        ..Default::default()
    };
    let mut pi = PROCESS_INFORMATION::default();
    unsafe {
        match CreateProcessW(
            PCWSTR::null(),
            Some(PWSTR(cmd.as_mut_ptr())),
            None,
            None,
            false,
            flags,
            None,
            PCWSTR::null(),
            &si,
            &mut pi,
        ) {
            Ok(()) => {
                let _ = CloseHandle(pi.hThread);
                let _ = CloseHandle(pi.hProcess);
                format!("pid:{}", pi.dwProcessId)
            }
            Err(e) => format!("err:{} ({})", e.code().0 as u32 & 0xffff, e.message()),
        }
    }
}

fn var_i4(v: i32) -> VARIANT {
    let mut x = VARIANT::default();
    unsafe {
        let inner = &mut *x.Anonymous.Anonymous;
        inner.vt = VT_I4;
        inner.Anonymous.lVal = v;
    }
    x
}

fn var_bstr(s: &str) -> VARIANT {
    let mut x = VARIANT::default();
    unsafe {
        let inner = &mut *x.Anonymous.Anonymous;
        inner.vt = VT_BSTR;
        inner.Anonymous.bstrVal = ManuallyDrop::new(BSTR::from(s));
    }
    x
}

// shell_execute_via_explorer asks the Explorer that owns the desktop of this
// session to start file, so the new process is Explorer's child.
unsafe fn shell_execute_via_explorer(file: &Path, args: &str) -> windows::core::Result<()> {
    unsafe {
        let _ = CoInitializeEx(None, COINIT_APARTMENTTHREADED);
        let shell_windows: IShellWindows = CoCreateInstance(&ShellWindows, None, CLSCTX_LOCAL_SERVER)?;
        let loc = var_i4(CSIDL_DESKTOP as i32);
        let empty = VARIANT::default();
        let mut hwnd = 0i32;
        let disp: IDispatch =
            shell_windows.FindWindowSW(&loc, &empty, SWC_DESKTOP, &mut hwnd, SWFO_NEEDDISPATCH)?;
        let provider: IServiceProvider = disp.cast()?;
        let browser: IShellBrowser = provider.QueryService(&SID_STopLevelBrowser)?;
        let view: IShellView = browser.QueryActiveShellView()?;
        let view_disp: IDispatch = view.GetItemObject(SVGIO_BACKGROUND)?;
        let folder_view: IShellFolderViewDual = view_disp.cast()?;
        let app: IDispatch = folder_view.Application()?;
        let shell: IShellDispatch2 = app.cast()?;
        shell.ShellExecute(
            &BSTR::from(file.to_string_lossy().as_ref()),
            &var_bstr(args),
            &var_bstr(""),
            &var_bstr("open"),
            &var_i4(0),
        )
    }
}

fn uds_get(path: &str) -> i32 {
    let mut stream = match uds_windows::UnixStream::connect(path) {
        Ok(s) => s,
        Err(e) => {
            println!("RUST_GET_ERR connect: {e} (os error {:?})", e.raw_os_error());
            return 1;
        }
    };
    if let Err(e) = stream.write_all(b"GET /whoami HTTP/1.0\r\nHost: localhost\r\n\r\n") {
        println!("RUST_GET_ERR write: {e}");
        return 1;
    }
    let mut resp = String::new();
    if let Err(e) = stream.read_to_string(&mut resp) {
        println!("RUST_GET_ERR read: {e}");
        return 1;
    }
    let status = resp.lines().next().unwrap_or("");
    let body = resp.split("\r\n\r\n").nth(1).unwrap_or("");
    println!("RUST_GET_OK {status} {body}");
    0
}
