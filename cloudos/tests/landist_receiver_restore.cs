using System;
using System.Collections.Generic;
using System.Diagnostics;
using System.Globalization;
using System.IO;
using System.IO.Ports;
using System.Management;
using System.Net.NetworkInformation;
using System.Reflection;
using System.Runtime.InteropServices;
using System.Security.Cryptography;
using System.Text;
using System.Text.RegularExpressions;
using System.Threading.Tasks;
using Microsoft.Win32;

internal static class LandistReceiverRestore
{
    private const string Local = @"C:\Users\CloudLab1820\AppData\Local";
    private const string Sentinel = "CloudOS-Landist-QA-Personal-Sentinel.txt";
    private const string PatternPrefix = "LANDIST_RECEIVER_RESTORE:";

    [DllImport("kernel32.dll", SetLastError = true)]
    [return: MarshalAs(UnmanagedType.Bool)]
    private static extern bool IsNativeVhdBoot([MarshalAs(UnmanagedType.Bool)] out bool native);
    [DllImport("kernel32.dll")]
    private static extern uint WTSGetActiveConsoleSessionId();
    [DllImport("user32.dll")]
    private static extern IntPtr GetShellWindow();
    [DllImport("user32.dll", CharSet = CharSet.Unicode)]
    private static extern IntPtr FindWindow(string name, string title);
    [DllImport("user32.dll")]
    private static extern bool IsWindowVisible(IntPtr window);
    [DllImport("user32.dll")]
    private static extern uint GetWindowThreadProcessId(IntPtr window, out int process);
    [DllImport("user32.dll", SetLastError = true)]
    private static extern IntPtr OpenInputDesktop(uint flags, bool inherit, uint access);
    [DllImport("user32.dll", CharSet = CharSet.Unicode, SetLastError = true)]
    private static extern bool GetUserObjectInformation(IntPtr handle, int index, StringBuilder name, int bytes, out int needed);
    [DllImport("user32.dll")]
    private static extern bool CloseDesktop(IntPtr desktop);
    [DllImport("kernel32.dll", CharSet = CharSet.Unicode, SetLastError = true)]
    private static extern uint GetFileAttributes(string path);
    [DllImport("kernel32.dll", CharSet = CharSet.Unicode, SetLastError = true)]
    private static extern bool GetVolumeInformation(string root, StringBuilder label, int labelSize, out uint serial,
        out uint maxComponent, out uint flags, StringBuilder filesystem, int filesystemSize);

    private static void Require(bool valid, string reason)
    {
        if (!valid) throw new InvalidOperationException(reason);
    }

    private static bool Hex(string value, int length)
    {
        return Regex.IsMatch(value, "\\A[a-f0-9]{" + length + "}\\z") && value.Trim('0').Length > 0;
    }

    private static string LowerHex(byte[] bytes)
    {
        return BitConverter.ToString(bytes).Replace("-", "").ToLowerInvariant();
    }

    private static void CheckDirectory(string path)
    {
        DirectoryInfo item = new DirectoryInfo(path);
        while (item != null)
        {
            FileAttributes attributes = File.GetAttributes(item.FullName);
            Require((attributes & (FileAttributes.Directory | FileAttributes.ReparsePoint)) == FileAttributes.Directory,
                "unsafe directory or reparse point");
            item = item.Parent;
        }
    }

    private static byte[] ReadSmall(string path, int limit)
    {
        CheckDirectory(Path.GetDirectoryName(path));
        FileAttributes attributes = File.GetAttributes(path);
        Require((attributes & (FileAttributes.Directory | FileAttributes.ReparsePoint | FileAttributes.Device)) == 0,
            "not a plain evidence file");
        using (FileStream input = new FileStream(path, FileMode.Open, FileAccess.Read, FileShare.Read))
        {
            long length = input.Length;
            Require(length > 0 && length <= limit, "invalid evidence file size");
            byte[] bytes = new byte[(int)length];
            int offset = 0;
            while (offset < bytes.Length)
            {
                int count = input.Read(bytes, offset, bytes.Length - offset);
                Require(count > 0, "short evidence file read");
                offset += count;
            }
            Require(input.ReadByte() == -1, "evidence file grew during read");
            return bytes;
        }
    }

    private static Dictionary<string, string> ReadPlan(string directory)
    {
        string text = Encoding.ASCII.GetString(ReadSmall(Path.Combine(directory, "landist_receiver_restore.plan"), 4096));
        var plan = new Dictionary<string, string>(StringComparer.Ordinal);
        foreach (string row in text.TrimEnd('\n').Split('\n'))
        {
            int equals = row.IndexOf('=');
            Require(equals > 0 && equals < row.Length - 1, "invalid media plan row");
            plan.Add(row.Substring(0, equals), row.Substring(equals + 1));
        }
        Require(plan.Count == 12 && (plan["phase"] == "first" || plan["phase"] == "restored") && Hex(plan["run"], 32) &&
            Hex(plan["evidence"], 64) && Hex(plan["r2Nonce"], 24) && Hex(plan["r3Nonce"], 24) && plan["r2Nonce"] != plan["r3Nonce"] &&
            Hex(plan["r2Release"], 64) && Hex(plan["r3Release"], 64) && plan["r2Release"] != plan["r3Release"], "invalid media evidence plan");
        Guid machine;
        Require(Guid.TryParseExact(plan["uuid"], "D", out machine) && machine != Guid.Empty && plan["uuid"] == machine.ToString("D"), "invalid receiver UUID");
        Require(plan["personal"] == "none" || Regex.IsMatch(plan["personal"], "\\A[D-Z]:,[a-f0-9]{8},[a-f0-9]{64}\\z"), "invalid personal sentinel policy");
        long boot;
        Require(plan["phase"] == "first" ? plan["boot"] == "-" && plan["volume"] == "-" && plan["token"] == "-" :
            long.TryParse(plan["boot"], NumberStyles.None, CultureInfo.InvariantCulture, out boot) && boot > 0 &&
            Hex(plan["volume"], 8) && Hex(plan["token"], 32), "invalid first-boot evidence");
        return plan;
    }

    private static string QueryOne(string statement, string field)
    {
        var options = new EnumerationOptions { ReturnImmediately = true, Timeout = TimeSpan.FromSeconds(8), Rewindable = false };
        using (var search = new ManagementObjectSearcher(new ManagementScope(@"\\.\root\cimv2"), new ObjectQuery(statement), options))
        using (var result = search.Get())
        {
            string value = null;
            foreach (ManagementObject item in result)
            {
                using (item)
                {
                    Require(value == null, "ambiguity in local WMI evidence");
                    value = item[field] as string;
                    Require(!String.IsNullOrEmpty(value), "missing local WMI evidence");
                }
            }
            Require(value != null, "empty local WMI evidence");
            return value;
        }
    }

    private static void CheckOffline()
    {
        foreach (NetworkInterface nic in NetworkInterface.GetAllNetworkInterfaces())
        {
            OperationalStatus status = nic.OperationalStatus;
            Require(nic.NetworkInterfaceType == NetworkInterfaceType.Loopback || status == OperationalStatus.Down ||
                status == OperationalStatus.NotPresent || status == OperationalStatus.LowerLayerDown, "non-loopback adapter is not down");
        }
    }

    private static void CheckNativeDesktop()
    {
        bool native;
        Require(IsNativeVhdBoot(out native) && native, "not running Windows native VHD boot");
        using (Process current = Process.GetCurrentProcess())
        {
            Require(current.SessionId > 0 && current.SessionId == WTSGetActiveConsoleSessionId(), "not the Windows local console session");
            IntPtr desktop = OpenInputDesktop(0, false, 1);
            Require(desktop != IntPtr.Zero, "cannot open input desktop");
            try
            {
                int bytes;
                var name = new StringBuilder(128);
                Require(GetUserObjectInformation(desktop, 2, name, 256, out bytes) && name.ToString() == "Default", "input desktop is locked");
            }
            finally { CloseDesktop(desktop); }
            IntPtr taskbar = FindWindow("Shell_TrayWnd", null);
            int shellPid, taskbarPid;
            GetWindowThreadProcessId(GetShellWindow(), out shellPid);
            GetWindowThreadProcessId(taskbar, out taskbarPid);
            Require(shellPid > 0 && shellPid == taskbarPid && IsWindowVisible(taskbar), "visible Explorer taskbar is missing");
            using (Process explorer = Process.GetProcessById(shellPid))
                Require(explorer.SessionId == current.SessionId && String.Equals(explorer.MainModule.FileName,
                    @"C:\Windows\explorer.exe", StringComparison.OrdinalIgnoreCase), "unexpected Explorer identity");
        }
    }

    private static void CheckCurrentLoader()
    {
        var start = new ProcessStartInfo(@"C:\Windows\System32\bcdedit.exe", "/enum {current}")
        {
            UseShellExecute = false, RedirectStandardOutput = true, CreateNoWindow = true
        };
        using (Process query = Process.Start(start))
        {
            Require(query != null, "cannot read the current Windows loader");
            Task<string> result = query.StandardOutput.ReadToEndAsync();
            if (!query.WaitForExit(8000))
            {
                query.Kill();
                throw new InvalidOperationException("current BCD check timed out");
            }
            Require(query.ExitCode == 0 && result.Wait(1000) && result.Result.Length <= 16384,
                "cannot read bounded current BCD from the local administrator console");
            Require(IsInstalledLoader(result.Result),
                "current BCD device and osdevice are not the installed CloudOS active.vhdx");
        }
    }

    private static bool IsInstalledLoader(string text)
    {
        var paths = Regex.Matches(text, @"(?im)^[^\s\r\n]+[^\r\n]*?[ \t]+vhd=(\[(?:[A-Z]:|locate|\\Device\\HarddiskVolume[0-9]+)\]\\CloudOS\\Boot\\active\.vhdx)[ \t]*\r?$");
        return paths.Count == 2 && Regex.Matches(text, @"(?i)\bvhd=").Count == 2 &&
            String.Equals(paths[0].Groups[1].Value, paths[1].Groups[1].Value, StringComparison.OrdinalIgnoreCase);
    }

    private static string VolumeSerial(string root)
    {
        uint serial, component, flags;
        var filesystem = new StringBuilder(32);
        Require(new DriveInfo(root).DriveType == DriveType.Fixed, "expected a fixed local volume");
        Require(GetVolumeInformation(root, null, 0, out serial, out component, out flags, filesystem, filesystem.Capacity) &&
            filesystem.ToString() == "NTFS", "expected NTFS volume metadata");
        return serial.ToString("x8", CultureInfo.InvariantCulture);
    }

    private static string CheckPersonal(string policy, string systemVolume)
    {
        string[] fields = policy.Split(',');
        string personalRoot = policy == "none" ? null : fields[0] + "\\";
        bool cacheSeen = false;
        foreach (DriveInfo drive in DriveInfo.GetDrives())
        {
            if (drive.DriveType != DriveType.Fixed || drive.Name == @"C:\" || drive.Name == personalRoot) continue;
            Require(!cacheSeen && drive.IsReady && drive.VolumeLabel == "WINCACHE", "unaccounted additional fixed volume; declare its test sentinel or unmount it before QA");
            cacheSeen = true;
        }
        if (personalRoot == null) return "none";
        string serial = VolumeSerial(personalRoot);
        Require(serial != systemVolume && serial == fields[1] && new DriveInfo(personalRoot).VolumeLabel != "WINCACHE", "wrong personal NTFS volume");
        using (SHA256 hash = SHA256.Create())
            Require(LowerHex(hash.ComputeHash(ReadSmall(Path.Combine(personalRoot, Sentinel), 4096))) == fields[2], "personal sentinel changed or is absent");
        return "verified";
    }

    private static void CheckMarker(string revision, string nonce)
    {
        string path = Path.Combine(Local, "CloudOS-Landist-QA-" + revision + ".txt");
        byte[] expected = Encoding.ASCII.GetBytes("CloudOS LAN final RC QA " + revision + " " + nonce + "\r\n");
        Require(Convert.ToBase64String(ReadSmall(path, 1024)) == Convert.ToBase64String(expected), "published " + revision + " marker differs");
    }

    private static string ScratchPath(string run, string token)
    {
        return Path.Combine(Local, "CloudOS-Landist-QA-Restore-" + run + "-" + token + ".tmp");
    }

    private static void RequireAbsent(string path)
    {
        uint attributes = GetFileAttributes(path);
        int error = Marshal.GetLastWin32Error();
        Require(attributes == UInt32.MaxValue && error == 2, "first-boot scratch file remains or absence could not be proven");
    }

    private static int Main(string[] args)
    {
        try
        {
            Require(args.Length == 0, "the read-only optical plan is the only input");
            string exe = Assembly.GetExecutingAssembly().Location;
            var media = new DriveInfo(Path.GetPathRoot(exe));
            Require(media.DriveType == DriveType.CDRom && media.VolumeLabel == "LANDIST_RESTORE", "not running from the LANDIST_RESTORE QA optical media");
            var plan = ReadPlan(Path.GetDirectoryName(exe));
            Require(Environment.MachineName.Equals("CL-LTSC-1820", StringComparison.OrdinalIgnoreCase) &&
                Environment.SystemDirectory.Equals(@"C:\Windows\System32", StringComparison.OrdinalIgnoreCase) &&
                Environment.GetFolderPath(Environment.SpecialFolder.LocalApplicationData).Equals(Local, StringComparison.OrdinalIgnoreCase),
                "not the enrolled LTSC acceptance guest/profile");
            using (RegistryKey version = Registry.LocalMachine.OpenSubKey(@"SOFTWARE\Microsoft\Windows NT\CurrentVersion"))
                Require(version != null && (string)version.GetValue("EditionID") == "EnterpriseS" &&
                    (string)version.GetValue("CurrentBuildNumber") == "19044", "not Windows LTSC 19044");
            string machine = QueryOne("SELECT UUID FROM Win32_ComputerSystemProduct", "UUID").ToLowerInvariant();
            Require(machine == plan["uuid"], "SMBIOS UUID does not match the enrolled receiver");
            CheckOffline();
            CheckNativeDesktop();
            CheckCurrentLoader();
            CheckDirectory(Local);
            string volume = VolumeSerial(@"C:\");
            Require(Hex(volume, 8), "missing Windows NTFS volume serial");
            long boot = ManagementDateTimeConverter.ToDateTime(QueryOne("SELECT LastBootUpTime FROM Win32_OperatingSystem", "LastBootUpTime")).ToFileTimeUtc();
            Require(boot > 0, "invalid local Windows boot timestamp");
            string personal = CheckPersonal(plan["personal"], volume);
            CheckMarker("r2", plan["r2Nonce"]);
            CheckMarker("r3", plan["r3Nonce"]);
            using (var port = new SerialPort("COM1", 115200, Parity.None, 8, StopBits.One))
            {
                port.WriteTimeout = 2000;
                port.Open();
                CheckOffline();
                string token = plan["token"];
                if (plan["phase"] == "first")
                {
                    byte[] random = new byte[16];
                    using (RandomNumberGenerator generator = RandomNumberGenerator.Create()) generator.GetBytes(random);
                    token = LowerHex(random);
                    Require(Hex(token, 32), "invalid random scratch identity");
                    string path = ScratchPath(plan["run"], token);
                    byte[] bytes = Encoding.ASCII.GetBytes(token + "\r\n");
                    using (var output = new FileStream(path, FileMode.CreateNew, FileAccess.Write, FileShare.None, 4096, FileOptions.WriteThrough))
                    {
                        output.Write(bytes, 0, bytes.Length);
                        output.Flush(true);
                    }
                    Require(Convert.ToBase64String(ReadSmall(path, 64)) == Convert.ToBase64String(bytes), "scratch file readback differs");
                }
                else
                {
                    Require(boot > Int64.Parse(plan["boot"], CultureInfo.InvariantCulture) && volume == plan["volume"],
                        "restore acceptance requires a later Windows boot on the same NTFS volume");
                    RequireAbsent(ScratchPath(plan["run"], token));
                }
                string line = String.Join(":", plan["run"], plan["phase"], plan["evidence"], machine, plan["r3Release"],
                    boot.ToString(CultureInfo.InvariantCulture), volume, token, personal);
                port.Write(PatternPrefix + line + "\r\n");
                Console.WriteLine(PatternPrefix + line);
            }
            return 0;
        }
        catch (Exception error)
        {
            Console.Error.WriteLine("LANDIST_RECEIVER_RESTORE_REFUSED: " + error.Message);
            return 1;
        }
    }
}
