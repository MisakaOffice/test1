using System;
using System.Diagnostics;
using System.IO;
using System.IO.Ports;
using System.Reflection;
using System.Runtime.InteropServices;
using System.Text;
using System.Windows.Forms;

internal static class LandistWindowsProbe
{
    private const string Attempt = "LANDIST_ATTEMPT_PLACEHOLDER";
    private const string Revision = "r2";

    [DllImport("kernel32.dll", SetLastError = true)]
    private static extern bool IsNativeVhdBoot([MarshalAs(UnmanagedType.Bool)] out bool native);
    [DllImport("kernel32.dll")]
    private static extern uint WTSGetActiveConsoleSessionId();
    [DllImport("kernel32.dll")]
    private static extern bool CloseHandle(IntPtr handle);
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
    [DllImport("advapi32.dll", SetLastError = true)]
    private static extern bool OpenProcessToken(IntPtr process, uint access, out IntPtr token);
    [DllImport("advapi32.dll", CharSet = CharSet.Unicode, SetLastError = true)]
    private static extern bool LookupPrivilegeValue(string machine, string name, out long luid);
    [StructLayout(LayoutKind.Sequential, Pack = 4)]
    private struct TokenPrivileges
    {
        public uint Count;
        public long Luid;
        public uint Attributes;
    }
    [DllImport("advapi32.dll", SetLastError = true)]
    private static extern bool AdjustTokenPrivileges(IntPtr token, bool disableAll, ref TokenPrivileges state,
        uint unusedLength, IntPtr unusedPrevious, IntPtr unusedRequired);
    [DllImport("user32.dll", SetLastError = true)]
    private static extern bool ExitWindowsEx(uint flags, uint reason);

    private static void Require(bool valid, string stage)
    {
        if (!valid) throw new InvalidOperationException(stage);
    }

    private static int CheckConsole()
    {
        bool native;
        Require(IsNativeVhdBoot(out native) && native, "native VHD boot");
        using (Process current = Process.GetCurrentProcess())
        {
            Require(current.SessionId > 0 && current.SessionId == WTSGetActiveConsoleSessionId(), "interactive console session");
            IntPtr desktop = OpenInputDesktop(0, false, 1);
            Require(desktop != IntPtr.Zero, "open active input desktop");
            try
            {
                int required;
                StringBuilder name = new StringBuilder(128);
                Require(GetUserObjectInformation(desktop, 2, name, 256, out required) && name.ToString() == "Default", "unlocked input desktop");
            }
            finally { CloseDesktop(desktop); }
            IntPtr taskbar = FindWindow("Shell_TrayWnd", null);
            int shellPid, taskbarPid;
            GetWindowThreadProcessId(GetShellWindow(), out shellPid);
            GetWindowThreadProcessId(taskbar, out taskbarPid);
            Require(shellPid > 0 && shellPid == taskbarPid && IsWindowVisible(taskbar), "visible Explorer shell");
            using (Process explorer = Process.GetProcessById(shellPid))
            {
                Require(explorer.SessionId == current.SessionId &&
                    String.Equals(explorer.MainModule.FileName, @"C:\Windows\explorer.exe", StringComparison.OrdinalIgnoreCase), "Explorer identity");
            }
            return shellPid;
        }
    }

    private static void EnableLocalShutdown()
    {
        using (Process current = Process.GetCurrentProcess())
        {
            IntPtr token;
            Require(OpenProcessToken(current.Handle, 0x28, out token), "open process token");
            try
            {
                TokenPrivileges state = new TokenPrivileges { Count = 1, Attributes = 2 };
                Require(LookupPrivilegeValue(null, "SeShutdownPrivilege", out state.Luid), "look up local shutdown privilege");
                bool adjusted = AdjustTokenPrivileges(token, false, ref state, 0, IntPtr.Zero, IntPtr.Zero);
                int error = Marshal.GetLastWin32Error();
                Require(adjusted && error == 0, "enable local shutdown privilege: " + error);
            }
            finally { CloseHandle(token); }
        }
    }

    [STAThread]
    private static void Main()
    {
        try
        {
            DriveInfo media = new DriveInfo(Path.GetPathRoot(Assembly.GetExecutingAssembly().Location));
            Require(media.DriveType == DriveType.CDRom && media.VolumeLabel == "LANDIST_QA", "probe is not running from its QA disc");
            Require(String.Equals(Environment.MachineName, "CL-LTSC-1820", StringComparison.OrdinalIgnoreCase), "QA computer name: " + Environment.MachineName);
            Require(String.Equals(Environment.SystemDirectory, @"C:\Windows\System32", StringComparison.OrdinalIgnoreCase), "QA Windows system directory: " + Environment.SystemDirectory);
            using (var key = Microsoft.Win32.Registry.LocalMachine.OpenSubKey(@"SOFTWARE\Microsoft\Windows NT\CurrentVersion"))
                Require((string)key.GetValue("EditionID") == "EnterpriseS" && (string)key.GetValue("CurrentBuildNumber") == "19044", "LTSC identity");
            int shellPid = CheckConsole();
            string directory = Environment.GetFolderPath(Environment.SpecialFolder.LocalApplicationData);
            Require(String.Equals(directory, @"C:\Users\CloudLab1820\AppData\Local", StringComparison.OrdinalIgnoreCase), "QA profile: " + directory);
            EnableLocalShutdown();
            using (SerialPort port = new SerialPort("COM1", 115200, Parity.None, 8, StopBits.One))
            {
                port.WriteTimeout = 2000;
                port.Open();
                string path = Path.Combine(directory, "CloudOS-Landist-QA-" + Revision + ".txt");
                string value = "CloudOS LAN final RC QA " + Revision + " " + Attempt + "\r\n";
                byte[] bytes = Encoding.ASCII.GetBytes(value);
                using (FileStream output = new FileStream(path, FileMode.CreateNew, FileAccess.Write, FileShare.None))
                {
                    output.Write(bytes, 0, bytes.Length);
                    output.Flush(true);
                }
                Require(Convert.ToBase64String(File.ReadAllBytes(path)) == Convert.ToBase64String(bytes), "Windows marker readback");
                port.Write("LANDIST_WINDOWS:" + Attempt + ":" + Revision + ":nativeVhd=True:marker=True:explorer=" + shellPid + "\r\n");
            }
            Require(ExitWindowsEx(0x08, 0x80040001), "Windows full power-off request: " + Marshal.GetLastWin32Error());
        }
        catch (Exception error)
        {
            MessageBox.Show(error.GetType().Name + ": " + error.Message, "Landist QA " + Attempt,
                MessageBoxButtons.OK, MessageBoxIcon.Error);
        }
    }
}
