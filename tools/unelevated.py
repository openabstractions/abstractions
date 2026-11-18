"""Run a command without elevation.

  py scripts/unelevated.py -- COMMAND [ARGUMENT ...]

On Windows, when this process is elevated, the command runs under this
process's own token with the Administrators group set to deny-only, every
privilege but change-notify removed and the integrity level lowered to
medium: a token that reads as not elevated, as a person's ordinary terminal
does. The hosted Windows runners of public CI run elevated, and OA refuses
to start a box from an elevated session; the box tests start the way the
person's terminal would. Anywhere else the command runs as it is. The exit
code is the command's own. When the unelevated token or the process cannot be
made, the exact error is printed, the command does not run, and the exit code is 1.
"""
import ctypes
from ctypes import wintypes as w
import subprocess
import sys

TOKEN_QUERY, TOKEN_DUPLICATE, TOKEN_ASSIGN_PRIMARY, TOKEN_ADJUST_DEFAULT = 0x0008, 0x0002, 0x0001, 0x0080
TOKEN_ELEVATION, TOKEN_INTEGRITY_LEVEL = 20, 25
DISABLE_MAX_PRIVILEGE = 0x1
WIN_BUILTIN_ADMINISTRATORS_SID, WIN_MEDIUM_LABEL_SID = 26, 67
SE_GROUP_INTEGRITY = 0x20
HANDLE_FLAG_INHERIT = 0x1
STARTF_USESTDHANDLES = 0x100
INFINITE = 0xFFFFFFFF
SECURITY_MAX_SID_SIZE = 68


class SidAndAttributes(ctypes.Structure):
    _fields_ = [('Sid', ctypes.c_void_p), ('Attributes', w.DWORD)]


class StartupInfo(ctypes.Structure):
    _fields_ = [('cb', w.DWORD), ('lpReserved', w.LPWSTR), ('lpDesktop', w.LPWSTR), ('lpTitle', w.LPWSTR),
                ('dwX', w.DWORD), ('dwY', w.DWORD), ('dwXSize', w.DWORD), ('dwYSize', w.DWORD),
                ('dwXCountChars', w.DWORD), ('dwYCountChars', w.DWORD), ('dwFillAttribute', w.DWORD),
                ('dwFlags', w.DWORD), ('wShowWindow', w.WORD), ('cbReserved2', w.WORD), ('lpReserved2', ctypes.c_void_p),
                ('hStdInput', w.HANDLE), ('hStdOutput', w.HANDLE), ('hStdError', w.HANDLE)]


class ProcessInformation(ctypes.Structure):
    _fields_ = [('hProcess', w.HANDLE), ('hThread', w.HANDLE), ('dwProcessId', w.DWORD), ('dwThreadId', w.DWORD)]


def api():
    advapi32 = ctypes.WinDLL('advapi32', use_last_error=True)
    kernel32 = ctypes.WinDLL('kernel32', use_last_error=True)
    kernel32.GetCurrentProcess.restype = w.HANDLE
    kernel32.GetStdHandle.restype = w.HANDLE
    kernel32.GetStdHandle.argtypes = [w.DWORD]
    kernel32.SetHandleInformation.argtypes = [w.HANDLE, w.DWORD, w.DWORD]
    kernel32.WaitForSingleObject.argtypes = [w.HANDLE, w.DWORD]
    kernel32.GetExitCodeProcess.argtypes = [w.HANDLE, ctypes.POINTER(w.DWORD)]
    kernel32.CloseHandle.argtypes = [w.HANDLE]
    advapi32.OpenProcessToken.argtypes = [w.HANDLE, w.DWORD, ctypes.POINTER(w.HANDLE)]
    advapi32.GetTokenInformation.argtypes = [w.HANDLE, ctypes.c_int, ctypes.c_void_p, w.DWORD, ctypes.POINTER(w.DWORD)]
    advapi32.CreateWellKnownSid.argtypes = [ctypes.c_int, ctypes.c_void_p, ctypes.c_void_p, ctypes.POINTER(w.DWORD)]
    advapi32.CreateRestrictedToken.argtypes = [w.HANDLE, w.DWORD, w.DWORD, ctypes.POINTER(SidAndAttributes), w.DWORD,
                                               ctypes.c_void_p, w.DWORD, ctypes.c_void_p, ctypes.POINTER(w.HANDLE)]
    advapi32.SetTokenInformation.argtypes = [w.HANDLE, ctypes.c_int, ctypes.c_void_p, w.DWORD]
    advapi32.CreateProcessAsUserW.argtypes = [w.HANDLE, w.LPCWSTR, w.LPWSTR, ctypes.c_void_p, ctypes.c_void_p, w.BOOL,
                                              w.DWORD, ctypes.c_void_p, w.LPCWSTR, ctypes.POINTER(StartupInfo),
                                              ctypes.POINTER(ProcessInformation)]
    return advapi32, kernel32


def check(ok, what):
    if not ok:
        raise OSError(ctypes.get_last_error(), '%s failed: %s' % (what, ctypes.FormatError(ctypes.get_last_error())))


def own_token(advapi32, kernel32, access):
    token = w.HANDLE()
    check(advapi32.OpenProcessToken(kernel32.GetCurrentProcess(), access, ctypes.byref(token)), 'OpenProcessToken')
    return token


def elevated():
    """Whether this process's token is elevated (TokenElevation)."""
    advapi32, kernel32 = api()
    token = own_token(advapi32, kernel32, TOKEN_QUERY)
    try:
        value, size = w.DWORD(), w.DWORD()
        check(advapi32.GetTokenInformation(token, TOKEN_ELEVATION, ctypes.byref(value), ctypes.sizeof(value),
                                           ctypes.byref(size)), 'GetTokenInformation')
        return bool(value.value)
    finally:
        kernel32.CloseHandle(token)


def well_known_sid(advapi32, kind):
    buffer, size = ctypes.create_string_buffer(SECURITY_MAX_SID_SIZE), w.DWORD(SECURITY_MAX_SID_SIZE)
    check(advapi32.CreateWellKnownSid(kind, None, buffer, ctypes.byref(size)), 'CreateWellKnownSid')
    return buffer


def unelevated_token(advapi32, kernel32):
    """This process's token, Administrators deny-only, privileges removed, at medium integrity."""
    token = own_token(advapi32, kernel32, TOKEN_QUERY | TOKEN_DUPLICATE | TOKEN_ASSIGN_PRIMARY | TOKEN_ADJUST_DEFAULT)
    try:
        administrators = well_known_sid(advapi32, WIN_BUILTIN_ADMINISTRATORS_SID)
        disable = SidAndAttributes(ctypes.cast(administrators, ctypes.c_void_p), 0)
        restricted = w.HANDLE()
        check(advapi32.CreateRestrictedToken(token, DISABLE_MAX_PRIVILEGE, 1, ctypes.byref(disable), 0, None, 0, None,
                                             ctypes.byref(restricted)), 'CreateRestrictedToken')
    finally:
        kernel32.CloseHandle(token)
    medium = well_known_sid(advapi32, WIN_MEDIUM_LABEL_SID)
    label = SidAndAttributes(ctypes.cast(medium, ctypes.c_void_p), SE_GROUP_INTEGRITY)
    size = ctypes.sizeof(label) + ctypes.sizeof(medium)
    check(advapi32.SetTokenInformation(restricted, TOKEN_INTEGRITY_LEVEL, ctypes.byref(label), size),
          'SetTokenInformation(TokenIntegrityLevel)')
    return restricted


def run_unelevated(argv):
    """argv's exit code, run under unelevated_token with this process's standard handles."""
    advapi32, kernel32 = api()
    token = unelevated_token(advapi32, kernel32)
    info, process = StartupInfo(), ProcessInformation()
    info.cb = ctypes.sizeof(info)
    info.dwFlags = STARTF_USESTDHANDLES
    handles = [kernel32.GetStdHandle(n) for n in (w.DWORD(-10).value, w.DWORD(-11).value, w.DWORD(-12).value)]
    for handle in handles:
        if handle:
            kernel32.SetHandleInformation(handle, HANDLE_FLAG_INHERIT, HANDLE_FLAG_INHERIT)
    info.hStdInput, info.hStdOutput, info.hStdError = handles
    line = ctypes.create_unicode_buffer(subprocess.list2cmdline(argv))
    try:
        check(advapi32.CreateProcessAsUserW(token, None, line, None, None, True, 0, None, None, ctypes.byref(info),
                                            ctypes.byref(process)), 'CreateProcessAsUserW')
    finally:
        kernel32.CloseHandle(token)
    try:
        kernel32.WaitForSingleObject(process.hProcess, INFINITE)
        code = w.DWORD()
        check(kernel32.GetExitCodeProcess(process.hProcess, ctypes.byref(code)), 'GetExitCodeProcess')
        return code.value
    finally:
        kernel32.CloseHandle(process.hThread)
        kernel32.CloseHandle(process.hProcess)


def main(argv):
    if argv[:1] in (['-h'], ['--help']) or not argv:
        print(__doc__)
        return 0 if argv else 2
    if argv[0] == '--':
        argv = argv[1:]
    if sys.platform != 'win32' or not elevated():
        return subprocess.call(argv)
    print('unelevated: %s runs with a medium-integrity token' % subprocess.list2cmdline(argv), file=sys.stderr, flush=True)
    try:
        return run_unelevated(argv)
    except OSError as error:
        # The command never runs elevated: the job stops here with the exact error.
        print('unelevated: %s; %s did not run' % (error, subprocess.list2cmdline(argv)), file=sys.stderr, flush=True)
        return 1


if __name__ == '__main__':
    sys.exit(main(sys.argv[1:]))
