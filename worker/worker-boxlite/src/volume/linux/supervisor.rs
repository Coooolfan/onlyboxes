use std::ffi::{CString, OsStr};
use std::fs::{self, File};
use std::io::{self, BufRead, BufReader, Write};
use std::os::fd::AsRawFd;
use std::os::unix::ffi::OsStrExt;
use std::os::unix::fs::{FileTypeExt, MetadataExt, PermissionsExt};
use std::os::unix::net::UnixListener;
use std::path::{Path, PathBuf};
use std::process::{Child, Stdio};
use std::thread;
use std::time::{Duration, Instant};

use anyhow::{bail, ensure, Context, Result};

use super::config::Settings;
use super::{
    control_path, lease_dir, private_dir, remaining, tools, try_lock, Command, Lease, MountMode,
    Reply,
};
use crate::volume::{NoNbdDevice, ROOT};

pub(super) fn serve(lease: Lease, listener: UnixListener) -> Result<()> {
    let mut storage = Storage {
        lease,
        tools: tools::runtime()?,
        device: PathBuf::new(),
        device_lock: None,
        server: None,
        connected: false,
        used: false,
        mounted: false,
        stopped: false,
    };

    for stream in listener.incoming() {
        let mut stream = stream?;
        stream.set_read_timeout(Some(Duration::from_secs(10)))?;
        stream.set_write_timeout(Some(Duration::from_secs(10)))?;
        let mut payload = String::new();
        let result = BufReader::new(&stream).read_line(&mut payload);
        let mut released = false;
        let result = (|| {
            result?;
            match serde_json::from_str::<Command>(&payload)? {
                Command::Mount { mode, deadline } => {
                    remaining(deadline)?;
                    storage.attach(mode)
                }
                Command::Verify => storage.verify().map(|_| None),
                Command::Release => {
                    storage.release()?;
                    released = true;
                    Ok(None)
                }
            }
        })();
        let reply = match result {
            Ok(size_bytes) => Reply {
                size_bytes,
                ..Reply::default()
            },
            Err(err) => {
                eprintln!("{err:#}");
                Reply {
                    error: Some(format!("{err:#}")),
                    no_nbd_device: err.is::<NoNbdDevice>(),
                    ..Reply::default()
                }
            }
        };
        // A canceled client can leave before the operation finishes. Keep the
        // supervisor available for a subsequent release and report the state.
        if serde_json::to_writer(&mut stream, &reply).is_ok() {
            let _ = stream.write_all(b"\n");
        }
        if released {
            return Ok(());
        }
    }
    Ok(())
}

struct Storage {
    lease: Lease,
    tools: &'static Path,
    device: PathBuf,
    device_lock: Option<File>,
    server: Option<Child>,
    connected: bool,
    used: bool,
    mounted: bool,
    stopped: bool,
}

impl Storage {
    fn mount_path(&self) -> PathBuf {
        lease_dir(&self.lease.key).join("data")
    }

    fn nbd_socket(&self) -> PathBuf {
        control_path(&self.lease.id, "nbd")
    }

    fn reserve_device(&mut self) -> Result<()> {
        let locks = Path::new(ROOT).join("devices");
        private_dir(&locks)?;
        for entry in fs::read_dir("/dev")? {
            let entry = entry?;
            let name = entry.file_name();
            let Some(index) = name.to_str().and_then(|name| name.strip_prefix("nbd")) else {
                continue;
            };
            if index.is_empty() || !index.bytes().all(|c| c.is_ascii_digit()) {
                continue;
            }
            let Some(lock) = try_lock(&locks.join(&name))? else {
                continue;
            };
            let sys = Path::new("/sys/class/block").join(&name);
            if fs::read_to_string(sys.join("size")).is_ok_and(|size| size.trim() == "0")
                && matches!(fs::metadata(sys.join("pid")), Err(err) if err.kind() == io::ErrorKind::NotFound)
            {
                self.device = entry.path();
                self.device_lock = Some(lock);
                return Ok(());
            }
        }
        Err(NoNbdDevice.into())
    }

    fn start_server(&mut self, mode: MountMode) -> Result<()> {
        let settings = Settings::read(Path::new(&self.lease.config))?;
        let socket = self.nbd_socket();
        let access = Path::new(&self.lease.config).join("access");
        let stats = lease_dir(&self.lease.key).join("stats");
        let mut command = tools::command(self.tools, "nbdkit");
        command
            .args(["-f", "-U"])
            .arg(&socket)
            .arg(self.tools.join("lib/plugin.so"))
            .args([
                "blockSize=64K",
                "blockCacheSize=1024",
                "listBlocks=true",
                "statsFileMirrorInterval=1000",
            ])
            .arg(format!(
                "bucket={}/{}",
                settings.bucket,
                settings
                    .object_prefix(&self.lease.key)
                    .trim_end_matches('/')
            ))
            .arg(format!("baseURL={}", settings.endpoint))
            .arg(format!("accessFile={}", access.display()))
            .arg(format!("statsFileMirror={}", stats.display()))
            .stdin(Stdio::null());
        // s3backer reads the capacity of existing volumes from S3.
        if matches!(mode, MountMode::Format) {
            command.arg(format!("size={}", settings.size));
        }
        if !settings.region.is_empty() {
            command.arg(format!("region={}", settings.region));
        }
        let server = self.server.insert(command.spawn()?);
        let start = Instant::now();
        loop {
            if let Some(status) = server.try_wait()? {
                bail!("nbdkit exited during startup: {status}");
            }
            if fs::metadata(&socket).is_ok_and(|info| info.file_type().is_socket()) {
                return Ok(());
            }
            ensure!(
                start.elapsed() < Duration::from_secs(30),
                "nbdkit socket startup timed out"
            );
            thread::sleep(Duration::from_millis(50));
        }
    }

    fn attach(&mut self, mode: MountMode) -> Result<Option<u64>> {
        ensure!(self.server.is_none(), "volume already started");
        self.reserve_device()?;
        self.start_server(mode)?;
        tools::run(
            self.tools,
            "nbd-client",
            &[
                "-unix".as_ref(),
                self.nbd_socket().as_os_str(),
                self.device.as_os_str(),
            ],
        )?;
        self.connected = true;
        self.used = true;

        let mut fresh = false;
        if !matches!(mode, MountMode::Attach) {
            let signature = tools::run(
                self.tools,
                "wipefs",
                &[
                    "--noheadings".as_ref(),
                    "--output".as_ref(),
                    "TYPE".as_ref(),
                    self.device.as_os_str(),
                ],
            )?;
            match signature.as_str() {
                "" if matches!(mode, MountMode::Format) => {
                    tools::run(
                        self.tools,
                        "mke2fs",
                        &[
                            "-t".as_ref(),
                            "ext4".as_ref(),
                            "-q".as_ref(),
                            "-E".as_ref(),
                            "nodiscard,lazy_itable_init=0,lazy_journal_init=0".as_ref(),
                            self.device.as_os_str(),
                        ],
                    )?;
                    fresh = true;
                }
                "ext4" => {}
                _ => bail!("existing volume has no ext4 filesystem"),
            }
        }

        let mount = self.mount_path();
        private_dir(&mount)?;
        let source = c_path(&self.device)?;
        let target = c_path(&mount)?;
        syscall(unsafe {
            libc::mount(
                source.as_ptr(),
                target.as_ptr(),
                c"ext4".as_ptr(),
                libc::MS_NODEV | libc::MS_NOSUID,
                std::ptr::null(),
            )
        })?;
        self.mounted = true;
        if fresh {
            fs::set_permissions(&mount, fs::Permissions::from_mode(0o1777))?;
        }
        if matches!(mode, MountMode::Attach) {
            return Ok(None);
        }

        let device = self
            .device
            .file_name()
            .context("missing volume device name")?;
        let sectors = fs::read_to_string(Path::new("/sys/class/block").join(device).join("size"))?;
        let bytes = sectors
            .trim()
            .parse::<u64>()?
            .checked_mul(512)
            .filter(|bytes| *bytes != 0 && *bytes <= i64::MAX as u64)
            .context("invalid volume device size")?;
        Ok(Some(bytes))
    }

    fn verify(&mut self) -> Result<()> {
        let server = self.server.as_mut().context("storage process is missing")?;
        if let Some(status) = server.try_wait()? {
            bail!("storage process exited: {status}");
        }
        ensure!(self.mounted, "volume is not mounted");
        ensure!(
            fs::metadata(&self.device)?.rdev() == fs::metadata(self.mount_path())?.dev(),
            "volume mount changed"
        );
        Ok(())
    }

    fn release(&mut self) -> Result<()> {
        if self.mounted {
            self.verify()?;
            let mount = self.mount_path();
            let root = File::open(&mount)?;
            syscall(unsafe { libc::syncfs(root.as_raw_fd()) })?;
            drop(root);
            let target = c_path(&mount)?;
            syscall(unsafe { libc::umount(target.as_ptr()) })?;
            self.mounted = false;
        }
        if self.connected {
            tools::run(
                self.tools,
                "nbd-client",
                &["-d".as_ref(), self.device.as_os_str()],
            )?;
            self.connected = false;
        }
        if let Some(server) = &mut self.server {
            if server.try_wait()?.is_none() {
                syscall(unsafe { libc::kill(server.id() as libc::pid_t, libc::SIGTERM) })?;
                self.stopped = true;
            }
            let status = server.wait()?;
            ensure!(
                !self.used || self.stopped,
                "storage process exited before shutdown was requested"
            );
            ensure!(
                !self.stopped || status.success(),
                "nbdkit shutdown: {status}"
            );
        }
        self.device_lock = None;

        let dir = lease_dir(&self.lease.key);
        remove_if_exists(fs::remove_dir(self.mount_path()))?;
        for path in [
            self.nbd_socket(),
            dir.join("stats"),
            dir.join("storage.log"),
            dir.join("lease.json"),
        ] {
            remove_if_exists(fs::remove_file(path))?;
        }
        remove_if_exists(fs::remove_dir(dir))?;
        remove_if_exists(fs::remove_file(control_path(&self.lease.id, "sock")))?;
        Ok(())
    }
}

fn c_path(path: impl AsRef<OsStr>) -> Result<CString> {
    Ok(CString::new(path.as_ref().as_bytes())?)
}

fn syscall(result: libc::c_int) -> io::Result<()> {
    if result == -1 {
        return Err(io::Error::last_os_error());
    }
    Ok(())
}

fn remove_if_exists(result: io::Result<()>) -> io::Result<()> {
    match result {
        Err(err) if err.kind() == io::ErrorKind::NotFound => Ok(()),
        result => result,
    }
}
