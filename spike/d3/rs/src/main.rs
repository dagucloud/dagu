// Spike D3 probe: job membership, breakaway, Explorer relaunch, AF_UNIX client.
use std::io::{Read, Write};
use std::mem::{size_of, ManuallyDrop};
use std::path::{Path, PathBuf};
use std::{env, fs, thread, time::Duration};

use windows::core::{Interface, BOOL, BSTR, PCWSTR, PWSTR};
use windows::Win32::Foundation::{CloseHandle, HANDLE};
use windows::Win32::System::Com::{
    CoCreateInstance, CoInitializeEx, IDispatch, IServiceProvider, CLSCTX_LOCAL_SERVER,
    COINIT_APARTMENTTHREADED,
};
use windows::Win32::System::JobObjects::{
    AssignProcessToJobObject, CreateJobObjectW, IsProcessInJob,
    JobObjectBasicAccountingInformation, JobObjectBasicProcessIdList,
    JobObjectExtendedLimitInformation, QueryInformationJobObject, SetInformationJobObject,
    JOBOBJECT_BASIC_ACCOUNTING_INFORMATION, JOBOBJECT_EXTENDED_LIMIT_INFORMATION,
    JOB_OBJECT_LIMIT_KILL_ON_JOB_CLOSE,
};
use windows::Win32::System::RemoteDesktop::ProcessIdToSessionId;
use windows::Win32::System::Threading::{
    CreateProcessW, DeleteProcThreadAttributeList, GetCurrentProcess, GetCurrentProcessId,
    GetPriorityClass, InitializeProcThreadAttributeList, OpenProcess, UpdateProcThreadAttribute,
    CREATE_BREAKAWAY_FROM_JOB, CREATE_NO_WINDOW, EXTENDED_STARTUPINFO_PRESENT,
    LPPROC_THREAD_ATTRIBUTE_LIST, PROCESS_CREATE_PROCESS, PROCESS_CREATION_FLAGS,
    PROCESS_INFORMATION, PROCESS_QUERY_LIMITED_INFORMATION, PROC_THREAD_ATTRIBUTE_PARENT_PROCESS,
    STARTUPINFOEXW, STARTUPINFOW,
};
use windows::Win32::System::Variant::{VARIANT, VT_BSTR, VT_I4};
use windows::Win32::System::WindowsProgramming::GetUserNameW;
use windows::Win32::UI::Shell::{
    IShellBrowser, IShellDispatch2, IShellFolderViewDual, IShellView, IShellWindows,
    IsUserAnAdmin, ShellWindows, CSIDL_DESKTOP, SID_STopLevelBrowser, SVGIO_BACKGROUND,
    SWC_DESKTOP, SWFO_NEEDDISPATCH,
};
use windows::Win32::UI::WindowsAndMessaging::{GetShellWindow, GetWindowThreadProcessId};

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
        "relaunch" => relaunch(Path::new(&args[2])),
        "job" => println!("{}", identity()),
        "injob" => {
            for pid in &args[2..] {
                println!("pid={pid} {}", other_in_job(pid.parse().unwrap_or(0)));
            }
        }
        "uds-get" => std::process::exit(uds_get(&args[2])),
        _ => {
            eprintln!("usage: d3probe host|host-strict|child|relaunch|job|injob|uds-get");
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

fn err<E: std::fmt::Display>(step: &str) -> impl Fn(E) -> String + '_ {
    move |e| format!("err:{step}:{e}")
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
        // JOBOBJECT_BASIC_PROCESS_ID_LIST: two u32 counts, then the IDs.
        let mut list = vec![0usize; 1026];
        let list_res = QueryInformationJobObject(
            None,
            JobObjectBasicProcessIdList,
            list.as_mut_ptr() as *mut _,
            (list.len() * size_of::<usize>()) as u32,
            None,
        );
        let pids = match list_res {
            Ok(()) => {
                let n = (list[0] >> 32) as usize; // NumberOfProcessIdsInList on 64-bit
                list[1..1 + n.min(1024)]
                    .iter()
                    .map(|p| p.to_string())
                    .collect::<Vec<_>>()
                    .join(",")
            }
            Err(e) => format!("err:{e}"),
        };
        let flags = limits.BasicLimitInformation.LimitFlags.0;
        format!(
            "in_job=true limits={} limit_flags=0x{flags:x} breakaway_ok={} silent_breakaway_ok={} kill_on_job_close={} active_processes={} job_pids={pids}",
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

fn other_in_job(pid: u32) -> String {
    unsafe {
        let h = match OpenProcess(PROCESS_QUERY_LIMITED_INFORMATION, false, pid) {
            Ok(h) => h,
            Err(e) => return format!("in_job=err:open:{e}"),
        };
        let mut in_job = BOOL(0);
        let r = IsProcessInJob(h, None, &mut in_job);
        let _ = CloseHandle(h);
        match r {
            Ok(()) => format!("in_job={}", in_job.as_bool()),
            Err(e) => format!("in_job=err:{e}"),
        }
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

fn child_cmd(dir: &Path, name: &str) -> String {
    format!("\"{}\" child \"{}\" {name}", exe().display(), dir.display())
}

// host plays the task's action: it reports its job, starts one child with
// CREATE_BREAKAWAY_FROM_JOB, one without as a control, and relaunches through
// Explorer both ways, then stays alive so the task stays running.
fn host(dir: &Path) {
    log(dir, "host", &identity());
    let r = spawn(&child_cmd(dir, "breakaway"), CREATE_BREAKAWAY_FROM_JOB | CREATE_NO_WINDOW, None);
    log(dir, "host", &format!("spawn_breakaway={r}"));
    let r = spawn(&child_cmd(dir, "inside"), CREATE_NO_WINDOW, None);
    log(dir, "host", &format!("spawn_inside={r}"));
    relaunch(dir);
    thread::sleep(Duration::from_secs(1800));
}

// relaunch starts two children outside this process's job: one through the
// shell's ShellExecute, one with Explorer as its parent process.
fn relaunch(dir: &Path) {
    log(dir, "host", &shell_report());
    let args = format!("child \"{}\" shell", dir.display());
    let r = unsafe { shell_execute_via_explorer(&exe(), &args) };
    log(dir, "host", &format!("spawn_shell={}", r.unwrap_or_else(|e| e)));
    let r = match shell_pid() {
        Ok(pid) => unsafe {
            match OpenProcess(PROCESS_CREATE_PROCESS, false, pid) {
                Ok(parent) => spawn(&child_cmd(dir, "eparent"), CREATE_NO_WINDOW, Some(parent)),
                Err(e) => format!("err:open_explorer:{e}"),
            }
        },
        Err(e) => e,
    };
    log(dir, "host", &format!("spawn_eparent={r}"));
}

fn shell_pid() -> Result<u32, String> {
    unsafe {
        let hwnd = GetShellWindow();
        if hwnd.0.is_null() {
            return Err("err:no_shell_window".into());
        }
        let mut pid = 0u32;
        GetWindowThreadProcessId(hwnd, Some(&mut pid as *mut u32));
        Ok(pid)
    }
}

fn shell_report() -> String {
    let shell = shell_pid().map(|p| p.to_string()).unwrap_or_else(|e| e);
    let count = unsafe {
        let _ = CoInitializeEx(None, COINIT_APARTMENTTHREADED);
        CoCreateInstance::<_, IShellWindows>(&ShellWindows, None, CLSCTX_LOCAL_SERVER)
            .and_then(|w| w.Count())
            .map(|c| c.to_string())
            .unwrap_or_else(|e| format!("err:{e}"))
    };
    format!("shell_window_pid={shell} shell_windows_count={count}")
}

// child reports itself; a child outside the task's job also starts a
// grandchild with CREATE_BREAKAWAY_FROM_JOB, as the host would start start-all.
fn child(dir: &Path, name: &str) {
    log(dir, name, &identity());
    if name == "shell" || name == "eparent" {
        let gname = format!("{name}-breakaway");
        let r = spawn(&child_cmd(dir, &gname), CREATE_BREAKAWAY_FROM_JOB | CREATE_NO_WINDOW, None);
        log(dir, name, &format!("spawn_{gname}={r}"));
    }
    thread::sleep(Duration::from_secs(1800));
}

fn spawn(cmdline: &str, flags: PROCESS_CREATION_FLAGS, parent: Option<HANDLE>) -> String {
    let mut cmd: Vec<u16> = cmdline.encode_utf16().chain(Some(0)).collect();
    let mut si = STARTUPINFOEXW::default();
    si.StartupInfo.cb = size_of::<STARTUPINFOW>() as u32;
    let mut attrs = Vec::<u8>::new();
    let mut flags = flags;
    let mut parent_val = parent.unwrap_or_default();
    unsafe {
        if parent.is_some() {
            let mut size = 0usize;
            let _ = InitializeProcThreadAttributeList(None, 1, None, &mut size);
            attrs.resize(size, 0);
            si.lpAttributeList = LPPROC_THREAD_ATTRIBUTE_LIST(attrs.as_mut_ptr() as *mut _);
            if let Err(e) = InitializeProcThreadAttributeList(Some(si.lpAttributeList), 1, None, &mut size) {
                return format!("err:init_attrs:{e}");
            }
            if let Err(e) = UpdateProcThreadAttribute(
                si.lpAttributeList,
                0,
                PROC_THREAD_ATTRIBUTE_PARENT_PROCESS as usize,
                Some(&mut parent_val as *mut HANDLE as *const _),
                size_of::<HANDLE>(),
                None,
                None,
            ) {
                return format!("err:update_attrs:{e}");
            }
            si.StartupInfo.cb = size_of::<STARTUPINFOEXW>() as u32;
            flags |= EXTENDED_STARTUPINFO_PRESENT;
        }
        let mut pi = PROCESS_INFORMATION::default();
        let r = CreateProcessW(
            PCWSTR::null(),
            Some(PWSTR(cmd.as_mut_ptr())),
            None,
            None,
            false,
            flags,
            None,
            PCWSTR::null(),
            &si.StartupInfo,
            &mut pi,
        );
        if parent.is_some() {
            DeleteProcThreadAttributeList(si.lpAttributeList);
        }
        match r {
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
unsafe fn shell_execute_via_explorer(file: &Path, args: &str) -> Result<String, String> {
    unsafe {
        let _ = CoInitializeEx(None, COINIT_APARTMENTTHREADED);
        let shell_windows: IShellWindows =
            CoCreateInstance(&ShellWindows, None, CLSCTX_LOCAL_SERVER).map_err(err("create"))?;
        let loc = var_i4(CSIDL_DESKTOP as i32);
        let empty = VARIANT::default();
        let mut hwnd = 0i32;
        let disp: IDispatch = shell_windows
            .FindWindowSW(&loc, &empty, SWC_DESKTOP, &mut hwnd, SWFO_NEEDDISPATCH)
            .map_err(err("find_desktop"))?;
        let provider: IServiceProvider = disp.cast().map_err(err("provider"))?;
        let browser: IShellBrowser = provider.QueryService(&SID_STopLevelBrowser).map_err(err("browser"))?;
        let view: IShellView = browser.QueryActiveShellView().map_err(err("view"))?;
        let view_disp: IDispatch = view.GetItemObject(SVGIO_BACKGROUND).map_err(err("view_object"))?;
        let folder_view: IShellFolderViewDual = view_disp.cast().map_err(err("folder_view"))?;
        let app: IDispatch = folder_view.Application().map_err(err("application"))?;
        let shell: IShellDispatch2 = app.cast().map_err(err("dispatch2"))?;
        shell
            .ShellExecute(
                &BSTR::from(file.to_string_lossy().as_ref()),
                &var_bstr(args),
                &var_bstr(""),
                &var_bstr("open"),
                &var_i4(0),
            )
            .map_err(err("execute"))?;
        Ok("ok".into())
    }
}

fn uds_get(path: &str) -> i32 {
    let mut stream = match uds_windows::UnixStream::connect(path) {
        Ok(s) => s,
        Err(e) => {
            println!("RUST_GET_ERR connect: {e}");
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
