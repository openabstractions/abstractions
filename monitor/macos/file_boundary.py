"""Local release-build filesystem boundaries, including Windows deep paths.

Import installs a release-path diagnostic for extended spellings handed to child
processes. Import before modifying the environment: segments present at first
import are accepted only under that same variable. This snapshot is a diagnostic
caveat. CPython 3.12's direct CreateProcess audit command line is not reliable;
that event checks its executable, cwd and inherited environment only.
"""

from contextlib import contextmanager, ExitStack
import os
from pathlib import Path
import shutil
import stat
import subprocess
import sys
import tempfile
import threading


def windows_build_environment(temporary: Path) -> dict[str, str]:
    """Give an owned Windows build child only actual OS and explicit temp paths."""
    temporary=plain_path(temporary)
    local=extended_path(temporary)
    if (os.name!='nt' or not temporary.is_absolute() or local.is_symlink()
            or local.is_junction() or not local.is_dir()):
        raise ValueError('Windows build requires an ordinary absolute temporary directory')
    import ctypes
    from ctypes import wintypes
    kernel=ctypes.WinDLL('kernel32.dll',use_last_error=True,winmode=0x800)
    query=kernel.GetWindowsDirectoryW
    query.argtypes=[wintypes.LPWSTR,wintypes.UINT];query.restype=wintypes.UINT
    directory=ctypes.create_unicode_buffer(32768);length=query(directory,len(directory))
    if not 0<length<len(directory):raise ValueError('Windows directory proof unavailable')
    windows=Path(directory.value)
    if not windows.is_absolute() or not windows.is_dir():raise ValueError('Windows directory proof invalid')
    return {'SystemRoot':str(windows),'WINDIR':str(windows),'PATH':str(windows/'System32'),
            'TEMP':str(temporary),'TMP':str(temporary)}


def same_existing_file(left: os.PathLike[str] | str,
                       right: os.PathLike[str] | str) -> bool:
    """Compare existing filesystem identities; callers admit links and types.

    Equal bytes do not imply equal files. Lookup errors remain errors.
    """
    return os.path.samefile(extended_path(left), extended_path(right))


class NotLocal(ValueError):
    """A share, device or NT object spelling, refused before any open."""


def _drive_rest(name: str) -> str | None:
    """The drive path inside a \\\\?\\ spelling, or None for another kind."""
    rest = name[4:]
    return rest if len(rest) >= 3 and rest[0].isascii() and rest[0].isalpha() and rest[1:3] == ':\\' else None


def _comparable(name: str) -> bool:
    return 0 < len(name.encode('utf-8', 'surrogatepass')) <= 4096 and os.path.isabs(name) \
        and not any(char in name for char in '\0\r\n')


def _upcase(text: str) -> str:
    """Each UTF-16 code unit through the system uppercase table NTFS compares names with."""
    import array
    import ctypes
    upcase = ctypes.WinDLL('ntdll.dll').RtlUpcaseUnicodeChar
    upcase.argtypes = (ctypes.c_uint16,)
    upcase.restype = ctypes.c_uint16
    units = array.array('H', text.encode('utf-16-le', 'surrogatepass'))
    return array.array('H', (upcase(unit) for unit in units)).tobytes().decode('utf-16-le', 'surrogatepass')


def _long_spelling(name: str) -> str:
    """name with every 8.3 alias in its existing part expanded to the long name."""
    if '~' not in name:
        return name
    import ctypes
    from ctypes import wintypes
    query = ctypes.WinDLL('kernel32.dll', use_last_error=True).GetLongPathNameW
    query.argtypes = (wintypes.LPCWSTR, wintypes.LPWSTR, wintypes.DWORD)
    query.restype = wintypes.DWORD
    existing, rest = name, []
    while True:
        buffer = ctypes.create_unicode_buffer(32768)
        length = query(existing, buffer, len(buffer))
        if 0 < length < len(buffer):
            return os.path.join(buffer.value, *reversed(rest))
        parent, leaf = os.path.split(existing)
        if not leaf or parent == existing:
            return name
        rest.append(leaf)
        existing = parent


def _stored_spelling(path: os.PathLike[str] | str) -> str:
    """The one spelling a stored name takes, as fileid's storedSpelling gives it.

    On Windows forward slashes become backslashes, a \\\\?\\ drive path keeps
    its prefix only while a component ends in a dot or a space, any other path
    loses the trailing dots and spaces Win32 strips from a name, and an 8.3
    alias in the existing part expands to its long name. Elsewhere the name is
    cleaned; on macOS /var, /tmp and /etc take their /private form."""
    name = os.fspath(path)
    if os.name != 'nt':
        name = os.path.normpath(name)
        if sys.platform == 'darwin':
            for alias in ('/var', '/tmp', '/etc'):
                if name == alias or name.startswith(alias + '/'):
                    return '/private' + name
        return name
    name = name.replace('/', '\\')
    rest = _drive_rest(name) if name.startswith('\\\\?\\') else None
    if rest is not None:
        rest = os.path.normpath(rest)
        if any(part != part.rstrip('. ') for part in rest[3:].split('\\')):
            return '\\\\?\\' + rest
        return _long_spelling(rest)
    if name.startswith('\\\\'):
        return name
    drive, tail = os.path.splitdrive(name)
    parts = [part.rstrip('. ') or part for part in tail.split('\\')]
    return _long_spelling(os.path.normpath(drive + '\\'.join(parts)))


def _key_of(text: str) -> str:
    return _upcase(text) if os.name == 'nt' else text


def key(path: os.PathLike[str] | str) -> str:
    """The key stored today for a name: two names have one key exactly when
    their stored spellings are one name under the volume's case rule. On
    Windows that is the system uppercase table, elsewhere the bytes. Hard
    links with different names have two keys and a junction is not followed.
    An empty or relative name, as a record may hold it, keys as itself."""
    if isinstance(path, Place):
        return path.key
    name = os.fspath(path)
    return _key_of(_stored_spelling(name)) if _comparable(name) else name


def _local_spelling(name: str) -> str:
    if not _comparable(name):
        raise ValueError('a path needs an absolute name without NUL, CR or LF')
    if os.name == 'nt':
        spelled = name.replace('/', '\\')
        if spelled.startswith('\\??\\') or spelled.startswith('\\\\') and (
                not spelled.startswith('\\\\?\\') or _drive_rest(spelled) is None):
            raise NotLocal('share, device or NT object spelling: ' + name)
    return _stored_spelling(name)


class Place:
    """A path as OpenAbstractions holds it once it has entered: from a
    connected program, sys.executable, TEMP, a typed or configured path, a
    stored record or a listing. text is the spelling stored today and key the
    key stored today; file_id is read from the volume when asked. A Place
    never changes once made. place_of makes one."""
    __slots__ = ('text', 'key', '_local')

    def __init__(self, text: str, local: bool = True):
        object.__setattr__(self, 'text', text)
        object.__setattr__(self, 'key', _key_of(text))
        object.__setattr__(self, '_local', local)

    def __setattr__(self, name, value):
        raise AttributeError('a Place never changes')

    def __repr__(self) -> str:
        return f'Place({self.text!r})'

    def __fspath__(self) -> str:
        return self.text

    @property
    def file_id(self) -> tuple[int, int]:
        """The volume serial number and file index of the existing file, links
        followed. A missing or unreadable file raises its OSError; a Place off
        a local drive raises NotLocal and is never opened."""
        if not self._local:
            raise NotLocal('share, device or NT object spelling: ' + self.text)
        info = os.stat(extended_path(self.text))
        return info.st_dev, info.st_ino


def place_of(path: 'os.PathLike[str] | str | Place', *, off_local: bool = False) -> Place:
    """The Place of a path that enters from outside. A relative path is made
    absolute against the working folder; an absolute path is spelled as it is
    stored today (see _stored_spelling). Nothing on the path is opened except
    to expand an 8.3 alias. A share, device or NT object spelling raises
    NotLocal, unless off_local admits it as a name: then its text is kept as
    written, nothing is folded, and same and inside compare its exact text."""
    if isinstance(path, Place):
        return path
    name = os.fspath(path)
    if name and not os.path.isabs(name):
        name = os.path.abspath(name)
    try:
        return Place(_local_spelling(name))
    except NotLocal:
        if not off_local:
            raise
        return Place(name.replace('/', '\\') if os.name == 'nt' else name, local=False)


def _present(name: str) -> bool:
    try:
        os.lstat(extended_path(name))
        return True
    except FileNotFoundError:
        return False


def _one_name_in(folder: str, left: str, right: str) -> bool:
    """Whether folder's volume keeps left and right as one name: left is
    created in a probe folder of OpenAbstractions' own and right looked for."""
    if left == right:
        return True
    try:
        probe = tempfile.mkdtemp(prefix='.oa-name-probe-', dir=extended_path(folder))
    except OSError:
        return os.name == 'nt' and _upcase(left) == _upcase(right)
    try:
        Path(probe, left).touch()
        return _present(os.path.join(probe, right))
    except OSError:
        return os.name == 'nt' and _upcase(left) == _upcase(right)
    finally:
        remove_tree(probe)


def same(left: 'os.PathLike[str] | str | Place', right: 'os.PathLike[str] | str | Place') -> bool:
    """Whether two paths name one file, existing or not, as the volume decides.

    When both exist, file identity answers, so an 8.3 alias, a junction and
    its target and a \\\\?\\ spelling are one file. When one exists and the
    other does not, they are two. When neither exists, the folders above them
    are compared the same way and the two last names by the rule of the
    nearest existing folder. A path given as text enters through place_of; a
    Place off a local drive is one with another only when their texts are
    equal, case never folded, and nothing is opened. Lookup errors propagate."""
    a, b = place_of(left), place_of(right)
    if not (a._local and b._local):
        return a.text == b.text
    present = _present(a.text), _present(b.text)
    if all(present):
        return same_existing_file(a.text, b.text)
    if any(present):
        return False
    (left_folder, left_name), (right_folder, right_name) = os.path.split(a.text), os.path.split(b.text)
    if not left_name or not right_name or not same(left_folder, right_folder):
        return False
    folder = left_folder
    while not _present(folder):
        folder = os.path.dirname(folder)
    return _one_name_in(folder, left_name, right_name)


def _spelled_below(path: str, folder: str) -> bool:
    return path.startswith(folder.rstrip(os.sep) + os.sep)


def inside(path: 'os.PathLike[str] | str | Place', folder: 'os.PathLike[str] | str | Place') -> bool:
    """Whether path lies strictly inside folder.

    An existing folder decides by file identity: the deepest existing part of
    path is resolved through links, so a file reached through a junction
    counts where it lies, and each folder above it is compared with folder by
    identity. A folder that does not exist yet holds only a path spelled
    exactly below it, no case folded. A Place off a local drive is never
    opened and lies inside only when its text is spelled exactly below.
    Lookup errors propagate."""
    p, f = place_of(path), place_of(folder)
    if not (p._local and f._local) or not _present(f.text):
        return _spelled_below(p.text, f.text)
    folder_info = os.stat(extended_path(f.text))
    if not stat.S_ISDIR(folder_info.st_mode):
        return False
    target = folder_info.st_dev, folder_info.st_ino
    at = p.text
    while not _present(at):
        parent = os.path.dirname(at)
        if parent == at:
            return False
        at = parent
    real = Path(os.path.realpath(extended_path(at)))
    for candidate in (real.parents if at == p.text else (real, *real.parents)):
        info = os.stat(candidate)
        if (info.st_dev, info.st_ino) == target:
            return True
    return False


class OutsideRoot(ValueError):
    """An observed directory walk did not reach the admitted root identity."""


def relative_beneath_existing(path: os.PathLike[str] | str,
                              root: os.PathLike[str] | str, *, ordinary_file=False) -> Path:
    """Return an existing name's suffix beneath an existing directory identity.

    With ordinary_file, admit a file and directory without links or reparse
    points. Otherwise callers own link/type admission. This snapshot walks
    directory names; a multiply named file does not imply a unique parent.
    A ".." part is refused: the walk follows names, and a parent step in a
    name would let a path outside the root pass through the root's own name.
    """
    if any(part == ".." for part in Path(path).parts + Path(root).parts):
        raise ValueError("containment refuses a parent (..) part")
    if ordinary_file:
        ordinary_path(path, kind="file")
        ordinary_path(root, kind="directory")
    name, boundary = extended_path(path), extended_path(root)
    info = boundary.stat()
    if not stat.S_ISDIR(info.st_mode):
        raise ValueError("containment root must be a directory")
    leaf = name.stat()
    at = name if stat.S_ISDIR(leaf.st_mode) else name.parent
    suffix = [] if stat.S_ISDIR(leaf.st_mode) else [name.name]
    while True:
        if os.path.samefile(at, boundary):
            return Path(*reversed(suffix))
        parent = at.parent
        if parent == at:
            raise OutsideRoot("existing path outside admitted root")
        suffix.append(at.name)
        at = parent


def ordinary_path(path, *, kind=None, allow_missing=False):
    """Admit a name and all ancestors without links or reparse points.

    Missing suffixes are allowed only explicitly, beneath an existing directory.
    This is a snapshot admission; it does not provide write-race exclusion.
    """
    name = extended_path(path)
    missing = False
    leaf = None
    for part in (name, *name.parents):
        try:
            info = part.lstat()
        except FileNotFoundError:
            if not allow_missing:
                raise
            missing = True
            continue
        if stat.S_ISLNK(info.st_mode) or getattr(info, 'st_file_attributes', 0) & getattr(stat, 'FILE_ATTRIBUTE_REPARSE_POINT', 0):
            raise ValueError('path is linked or contains a reparse point')
        if leaf is None:
            leaf = info
            if missing and not stat.S_ISDIR(info.st_mode):
                raise ValueError('missing suffix requires an existing directory')
            if not missing and kind == 'file' and not stat.S_ISREG(info.st_mode):
                raise ValueError('path must be an ordinary file')
            if not missing and kind == 'directory' and not stat.S_ISDIR(info.st_mode):
                raise ValueError('path must be an ordinary directory')
        elif not stat.S_ISDIR(info.st_mode):
            raise ValueError('path ancestor must be a directory')
    if leaf is None:
        raise FileNotFoundError('path has no existing ancestor')
    return plain_path(name)


def relative_beneath_missing(path, root):
    """Admit a possibly missing suffix beneath an existing ordinary root.

    The existing-path owner validates parent syntax and asks filesystem identity.
    Only FileNotFoundError permits walking back to the nearest existing ancestor.
    """
    ordinary_path(root, kind='directory')
    try:
        result = relative_beneath_existing(path, root)
    except FileNotFoundError:
        pass
    else:
        ordinary_path(path)
        return result
    name = extended_path(path)
    ordinary_path(name, allow_missing=True)
    suffix = []
    while True:
        try:
            name.lstat()
            break
        except FileNotFoundError:
            suffix.append(name.name)
            name = name.parent
    return relative_beneath_existing(name, root).joinpath(*reversed(suffix))


def missing_child(root, relative):
    """Return a nonempty relative child after ordinary-root identity admission."""
    member = Path(relative)
    if member.anchor or not member.parts:
        raise ValueError('child must be a nonempty relative name')
    target = Path(root) / member
    suffix = relative_beneath_missing(target, root)
    if not suffix.parts:
        raise ValueError('child must be a nonempty relative name')
    return target


def _output_component(name):
    if not name or name in ('.', '..') or Path(name).is_reserved() or any(char in name for char in '/\\:\0'):
        raise ValueError('invalid output component')


def _windows_output_directory(path, held):
    """Create the leaf and its files relative to open directory handles."""
    import _winapi
    import ctypes as c
    from ctypes import wintypes as w
    import msvcrt

    class UnicodeString(c.Structure):
        _fields_ = [('length', w.USHORT), ('maximum', w.USHORT), ('data', w.LPWSTR)]

    class ObjectAttributes(c.Structure):
        _fields_ = [('length', w.ULONG), ('root', w.HANDLE), ('name', c.POINTER(UnicodeString)),
                    ('attributes', w.ULONG), ('security', c.c_void_p), ('quality', c.c_void_p)]

    class IOStatus(c.Structure):
        _fields_ = [('status_or_pointer', c.c_void_p), ('information', c.c_size_t)]

    if len(path.drive) != 2 or not path.drive[0].isascii() or not path.drive[0].isalpha() or path.drive[1] != ':':
        raise ValueError('output requires a local volume')
    drive_type = c.WinDLL('kernel32', use_last_error=True).GetDriveTypeW
    drive_type.argtypes, drive_type.restype = [w.LPCWSTR], w.UINT
    if drive_type(path.anchor) not in (2, 3, 5, 6):
        raise ValueError('output requires a local volume')
    native = c.WinDLL('ntdll')
    native.NtCreateFile.argtypes = (c.POINTER(w.HANDLE), w.ULONG, c.POINTER(ObjectAttributes),
                                   c.POINTER(IOStatus), c.c_void_p, w.ULONG, w.ULONG,
                                   w.ULONG, w.ULONG, c.c_void_p, w.ULONG)
    native.NtCreateFile.restype = w.LONG
    native.RtlNtStatusToDosError.argtypes, native.RtlNtStatusToDosError.restype = [w.LONG], w.ULONG

    def create(parent, name, directory, disposition):
        _output_component(name)
        size = len(name.encode('utf-16-le'))
        if size > 65532:
            raise ValueError('output component is too long')
        buffer = c.create_unicode_buffer(name, size // 2 + 1)
        component = UnicodeString(size, size + 2, c.cast(buffer, w.LPWSTR))
        # OBJ_DONT_REPARSE | OBJ_CASE_INSENSITIVE. Share reads alone.
        attributes = ObjectAttributes(c.sizeof(ObjectAttributes), parent, c.pointer(component), 0x1040)
        handle = w.HANDLE()
        access = 0x001000A1 if directory else 0x00100102
        # FILE_OPEN_REPARSE_POINT | FILE_SYNCHRONOUS_IO_NONALERT plus the required type.
        options = 0x00200020 | (0x1 if directory else 0x40)
        status = native.NtCreateFile(c.byref(handle), access, c.byref(attributes), c.byref(IOStatus()),
                                    None, 0, 1, disposition, options, None, 0)
        if status < 0:
            raise c.WinError(native.RtlNtStatusToDosError(status))
        return handle.value

    def descriptor(handle, flags):
        try:
            return msvcrt.open_osfhandle(handle, flags | os.O_BINARY)
        except OSError:
            _winapi.CloseHandle(handle)
            raise

    def hold(handle):
        fd = descriptor(handle, os.O_RDONLY)
        held.callback(os.close, fd)
        info = os.fstat(fd)
        if not stat.S_ISDIR(info.st_mode) or info.st_file_attributes & stat.FILE_ATTRIBUTE_REPARSE_POINT:
            raise ValueError('output directory is linked or contains a reparse point')
        return handle

    directory = hold(_winapi.CreateFile(path.anchor, 0x81, 1, 0, 3, 0x02200000, 0))
    for part in path.parts[1:-1]:
        directory = hold(create(directory, part, True, 3))  # FILE_OPEN_IF
    directory = hold(create(directory, path.name, True, 2))  # FILE_CREATE

    def write(name, data):
        fd = descriptor(create(directory, name, False, 2), os.O_WRONLY)
        with os.fdopen(fd, 'wb') as stream:
            stream.write(data)

    return write


@contextmanager
def fresh_output_directory(path):
    """Create a fresh local directory and exclusively write single-name children."""
    path = Path(path).absolute()
    if len(path.parts) < 2 or '..' in path.parts or path.is_reserved():
        raise ValueError('output requires a fresh physical directory path')
    with ExitStack() as held:
        if os.name == 'nt':
            yield _windows_output_directory(path, held)
            return

        flags = os.O_RDONLY | os.O_DIRECTORY | os.O_NOFOLLOW
        parent = os.open(path.anchor, flags)
        held.callback(os.close, parent)
        for component in path.parts[1:-1]:
            try:
                os.mkdir(component, 0o700, dir_fd=parent)
            except FileExistsError:
                pass
            parent = os.open(component, flags, dir_fd=parent)
            held.callback(os.close, parent)
        # mkdir does not return a handle on POSIX. Keep the final parent
        # under the effective user's control while we create and open its child.
        info = os.fstat(parent)
        if info.st_uid != os.geteuid() or info.st_mode & (stat.S_IWGRP | stat.S_IWOTH):
            raise ValueError('output parent must be controlled by the current user')
        os.mkdir(path.name, 0o700, dir_fd=parent)
        created = os.stat(path.name, dir_fd=parent, follow_symlinks=False)
        directory = os.open(path.name, flags, dir_fd=parent)
        held.callback(os.close, directory)
        identity = os.fstat(directory)
        if not os.path.samestat(created, identity):
            raise ValueError('output directory changed before writing')

        def verify():
            ordinary_path(path, kind='directory')
            if not os.path.samestat(identity, path.stat(follow_symlinks=False)):
                raise ValueError('output directory changed during writing')

        def write(name, data):
            _output_component(name)
            verify()
            options = os.O_WRONLY | os.O_CREAT | os.O_EXCL | os.O_NOFOLLOW
            fd = os.open(name, options, 0o600, dir_fd=directory)
            with os.fdopen(fd, 'wb') as stream:
                stream.write(data)

        yield write
        verify()


def extended_path(path: os.PathLike[str] | str) -> Path:
    absolute = Path(path).absolute()
    if os.name == "nt":
        name = str(absolute)
        if name.startswith("\\\\?\\"):
            return absolute
        if name.startswith("\\\\"):
            return Path("\\\\?\\UNC\\" + name[2:])
        return Path("\\\\?\\" + name)
    return absolute


def _is_reparse(name: os.PathLike[str] | str) -> bool:
    info = os.lstat(name)
    return stat.S_ISLNK(info.st_mode) or bool(
        getattr(info, "st_file_attributes", 0) & getattr(stat, "FILE_ATTRIBUTE_REPARSE_POINT", 0))


def _grant_owner(entry: os.PathLike[str] | str, root: Path) -> None:
    """Give the owner full control of one entry at or below root that is no link."""
    path = Path(entry)
    if path != root and root not in path.parents:
        raise PermissionError(f"refusing to change permissions outside the owned tree: {path}")
    if _is_reparse(path):
        raise ValueError(f"refusing to change permissions of a link: {path}")
    plain = str(path).removeprefix('\\\\?\\')
    done = subprocess.run(['icacls', plain, '/grant', '*S-1-3-4:(F)', '/L', '/Q'],
                          capture_output=True, text=True, check=False)
    if done.returncode:
        raise PermissionError(f"owner grant on {plain} failed: {(done.stdout + done.stderr).strip()}")


def remove_tree(path: os.PathLike[str] | str) -> None:
    """Remove one owned tree without following links or losing deep Windows files."""
    target = extended_path(path)
    if not os.path.lexists(target):
        return
    info = target.lstat()
    if stat.S_ISLNK(info.st_mode) or getattr(info, "st_file_attributes", 0) & getattr(stat, "FILE_ATTRIBUTE_REPARSE_POINT", 0):
        raise ValueError("refusing to recurse into a linked removal root")
    if not stat.S_ISDIR(info.st_mode):
        raise ValueError("removal root must be a directory")

    root_fd = None
    if os.name != 'nt':
        root_fd = os.open(target, os.O_RDONLY | os.O_DIRECTORY | os.O_NOFOLLOW)
        if not os.path.samestat(info, os.fstat(root_fd)):
            os.close(root_fd)
            raise ValueError('removal root changed before opening')

    def writable(function, name, error):
        if os.name == 'nt':
            # The read-only attribute and the ACL change only on entries that
            # are no link, so a link's target stays as it is.
            link = _is_reparse(name)
            try:
                if not link:
                    os.chmod(name, stat.S_IWRITE | stat.S_IREAD | stat.S_IEXEC)
                function(name)
                return
            except PermissionError:
                pass
            # A folder sealed to read and run for its owner: the owner may
            # still change its ACL. Full control of the refused entry gives
            # it DELETE. A link takes no grant, since icacls would change its
            # target; its parent inside the tree takes the grant instead.
            _grant_owner(os.path.dirname(name) if link else name, target)
            if not link:
                os.chmod(name, stat.S_IWRITE | stat.S_IREAD | stat.S_IEXEC)
            function(name)
            return
        failure = error if isinstance(error, BaseException) else error[1]
        relative = Path(name).relative_to(target)
        if (not isinstance(failure, PermissionError) or function not in (os.unlink, os.rmdir)
                or not relative.parts or any(part in ('.', '..') for part in relative.parts)):
            raise failure
        # POSIX unlink/rmdir needs write permission on its parent. Walk from
        # the pinned owned root, refusing links, and change only that directory.
        parent_fd = os.dup(root_fd)
        try:
            for component in relative.parts[:-1]:
                child_fd = os.open(component, os.O_RDONLY | os.O_DIRECTORY | os.O_NOFOLLOW, dir_fd=parent_fd)
                os.close(parent_fd)
                parent_fd = child_fd
            mode = os.fstat(parent_fd).st_mode
            os.fchmod(parent_fd, mode | stat.S_IWUSR | stat.S_IXUSR)
            function(relative.parts[-1], dir_fd=parent_fd)
        finally:
            os.close(parent_fd)

    try:
        if sys.version_info >= (3, 12):
            shutil.rmtree(target, onexc=writable)
        else:
            shutil.rmtree(target, onerror=writable)
    finally:
        if root_fd is not None:
            os.close(root_fd)


@contextmanager
def owned_temporary_tree(*, prefix: str, parent: Path):
    path = Path(tempfile.mkdtemp(prefix=prefix, dir=parent))
    try:
        yield path
    finally:
        remove_tree(path)


def plain_path(path: os.PathLike[str] | str) -> Path:
    """Return the spelling a child process receives for a path ``extended_path`` may have built."""
    name = os.fspath(path)
    if name.startswith("\\\\?\\UNC\\"):
        return Path("\\\\" + name[8:])
    if name.startswith("\\\\?\\"):
        return Path(name[4:])
    return Path(name)


# Both import spellings share the installed audit hook and its thread-local role.
_python_role = getattr(sys, '_openabstractions_selected_python_role', None)
if _python_role is None:
    _python_role = threading.local()
    sys._openabstractions_selected_python_role = _python_role


def _verify_python_role(role):
    path, stream, expected, checksum = role
    ordinary_path(path)
    before = os.fstat(stream.fileno())
    current = path.stat()
    if (not stat.S_ISREG(current.st_mode) or current.st_nlink != 1
            or not os.path.samestat(before, current)
            or (before.st_size, before.st_mtime_ns) != (current.st_size, current.st_mtime_ns)
            or checksum(path) != expected):
        raise ValueError('selected Python executable changed')
    after = path.stat()
    if (not os.path.samestat(before, after)
            or (before.st_size, before.st_mtime_ns) != (after.st_size, after.st_mtime_ns)):
        raise ValueError('selected Python executable changed during verification')


@contextmanager
def _selected_python_executable(path, expected, checksum):
    """Admit one descriptor-pinned build Python; caller owns its checksum owner."""
    if getattr(_python_role, 'value', None) is not None:
        raise ValueError('selected Python role cannot be nested')
    ordinary = plain_path(path)
    if (os.name != 'nt' or not ordinary.is_absolute() or _marked(ordinary)
            or ordinary.name != 'python.exe'):
        raise ValueError('selected Python requires an ordinary absolute executable')
    extended = extended_path(ordinary)
    for part in (extended, *extended.parents):
        info = part.lstat()
        if stat.S_ISLNK(info.st_mode) or getattr(info, 'st_file_attributes', 0) & stat.FILE_ATTRIBUTE_REPARSE_POINT:
            raise ValueError('selected Python path is linked')
    if extended.resolve() != extended or not same_existing_file(ordinary, extended):
        raise ValueError('selected Python spelling changes identity')
    with extended.open('rb') as stream:
        role = (extended, stream, expected, checksum)
        _verify_python_role(role)
        _python_role.value = role
        try:
            yield extended
        finally:
            _python_role.value = None
            _judged_popen.value = None


def _selected_python_spawn(event, executable, argv):
    role = getattr(_python_role, 'value', None)
    if event != 'subprocess.Popen' or role is None:
        return False
    if isinstance(argv, (str, bytes)):
        argv = _command_line_arguments(_text(argv))
    if not argv or _text(argv[0]) != str(role[0]):
        return False
    if executable is not None and _text(executable) != str(role[0]):
        return False
    _verify_python_role(role)
    return True


# --- Spawn guard -----------------------------------------------------------

EXTENDED_MARKERS = ("\\\\?\\", "\\??\\")
# multiprocessing's spawn start method calls _winapi.CreateProcess directly;
# os.startfile hands the shell a program, its arguments and a folder.
_SPAWN_EVENTS = frozenset(("subprocess.Popen", "os.system", "os.exec", "os.posix_spawn", "os.spawn",
                           "_winapi.CreateProcess", "os.startfile", "os.startfile/2"))


class ExtendedPathSpawnRefused(subprocess.SubprocessError):
    """A child process would have received the Windows extended path spelling."""


def _text(value):
    if isinstance(value, bytes):
        return value.decode("utf-8", "surrogateescape")
    if isinstance(value, os.PathLike):
        return _text(os.fspath(value))
    return value if isinstance(value, str) else None


def _marked(value):
    text = _text(value)
    return text is not None and any(marker in text for marker in EXTENDED_MARKERS)


def _command_line_arguments(line):
    """Use the Windows system command-line API for diagnostic argument positions."""
    try:
        import ctypes
        from ctypes import wintypes
        shell = ctypes.WinDLL('shell32.dll', use_last_error=True, winmode=0x800)
        kernel = ctypes.WinDLL('kernel32.dll', use_last_error=True, winmode=0x800)
        split = shell.CommandLineToArgvW
        split.restype = ctypes.POINTER(wintypes.LPWSTR)
        split.argtypes = (wintypes.LPCWSTR, ctypes.POINTER(ctypes.c_int))
        free = kernel.LocalFree
        free.argtypes = (ctypes.c_void_p,)
        free.restype = ctypes.c_void_p
        count = ctypes.c_int()
        vector = split(line, ctypes.byref(count))
        if not vector:
            return None
        try:
            return [vector[index] for index in range(count.value)]
        finally:
            free(ctypes.cast(vector, ctypes.c_void_p))
    except (AttributeError, OSError):
        return None

def _offending_arguments(args):
    """Return (index, argument) for each argv entry that holds an extended spelling."""
    text = _text(args)
    if text is not None:
        if not _marked(text):
            return []
        split = _command_line_arguments(text) if os.name == "nt" else None
        if split is None:
            return [(None, text)]
        found = [(index, value) for index, value in enumerate(split) if _marked(value)]
        return found or [(None, text)]
    try:
        values = list(args or ())
    except TypeError:
        return []
    return [(index, _text(value)) for index, value in enumerate(values) if _marked(value)]


def _segments(value):
    text = _text(value)
    return text.split(os.pathsep) if text is not None else []


def _variable(name):
    """An environment variable's name as the child's lookup compares it."""
    text = _text(name)
    return text.casefold() if os.name == "nt" and text is not None else text


def environment_entries(environment):
    """The (variable, segment) pairs of ``environment`` that hold the extended spelling."""
    return frozenset((_variable(name), segment) for name, value in environment.items()
                     for segment in _segments(value) if _marked(segment))


# The extended entries of the environment as this module first saw it. Both
# import names (file_boundary, scripts.file_boundary) share the first snapshot.
INHERITED_ENTRIES = getattr(sys, "_openabstractions_inherited_environment", None)
if INHERITED_ENTRIES is None:
    INHERITED_ENTRIES = environment_entries(os.environ)
    sys._openabstractions_inherited_environment = INHERITED_ENTRIES


def spawn_refusal(event, args, inherited=None):
    """Name what a spawn audit event would hand a child in the extended spelling, or None.

    ``inherited`` defaults to INHERITED_ENTRIES, the (variable, segment) pairs
    the session's environment held (see ``environment_entries``); a marked
    segment passes only under the variable that held it.
    """
    if event not in _SPAWN_EVENTS:
        return None
    # Audit argument shapes (CPython 3.8+ audit events table):
    #   subprocess.Popen (executable, args, cwd, env)   os.system (command,)
    #   os.exec / os.posix_spawn (path, args, env)       os.spawn (mode, path, args, env)
    #   _winapi.CreateProcess (application_name, command_line, current_directory)
    #   os.startfile (path, operation)    os.startfile/2 (path, operation, arguments, cwd, show_cmd)
    # The last three carry no environment; the child inherits os.environ.
    args = tuple(args) + (None,) * 5
    executable, argv, cwd, env = None, None, None, None
    if event == "subprocess.Popen":
        executable, argv, cwd, env = args[:4]
    elif event == "os.system":
        argv = args[0]
    elif event == "os.spawn":
        executable, argv, env = args[1:4]
    elif event == "_winapi.CreateProcess":
        # CPython 3.12.10 hands this event's command_line through a mismatched
        # format and it arrives as garbage ('\x04'); the program, folder and
        # inherited environment are what the guard can read.
        executable, cwd = args[0], args[2]
    elif event == "os.startfile":
        executable = args[0]
    elif event == "os.startfile/2":
        executable, argv, cwd = args[0], args[2], args[3]
    else:
        executable, argv, env = args[:3]
    selected_python = _selected_python_spawn(event, executable, argv)
    found = []
    if _marked(executable) and not selected_python:
        found.append("executable")
    if _marked(cwd):
        found.append("working directory")
    for index, _value in _offending_arguments(argv):
        if not (selected_python and index == 0):
            found.append("command line" if index is None else "argument " + str(index))
    # A child given no environment inherits this process's one. Entries the
    # session's environment held came from it (an installer once put a \\?\
    # entry into this machine's user PATH); tooling adds none, and copying
    # one into another variable is an addition.
    inherited = INHERITED_ENTRIES if inherited is None else inherited
    try:
        items = list((os.environ if env is None else env).items())
    except AttributeError:
        items = []
    for key, value in items:
        variable = _variable(key)
        added = [segment for segment in _segments(value)
                 if _marked(segment) and (variable, segment) not in inherited]
        if added:
            found.append("environment variable " + str(_text(key)))
    if not found:
        return None
    return ("refusing to start a child process (" + event + "): " + "; ".join(found)
            + ". The Windows extended spelling \\\\?\\ is for this process's own file I/O; CMD, CMake, "
            "MinGW, WiX, MSBuild and PowerShell 5.1 reject it. Pass the child file_boundary.plain_path(...).")


# subprocess.Popen on Windows raises its own audit event, with the child's
# real environment, and then calls _winapi.CreateProcess with the same
# executable and folder on the same thread. That call was judged with the
# environment it really passes; judging it again against os.environ would
# refuse a child whose caller handed it a cleaned environment.
_judged_popen = getattr(sys, '_openabstractions_judged_popen', None)
if _judged_popen is None:
    _judged_popen = threading.local()
    sys._openabstractions_judged_popen = _judged_popen


def _spawn_guard(event, args):
    if event not in _SPAWN_EVENTS:
        return
    if event == "_winapi.CreateProcess":
        judged, _judged_popen.value = getattr(_judged_popen, "value", None), None
        arguments = tuple(args) + (None,) * 3
        if judged is not None and judged == (_text(arguments[0]), _text(arguments[2])):
            return
    reason = spawn_refusal(event, args)
    if reason:
        raise ExtendedPathSpawnRefused(reason)
    if event == "subprocess.Popen" and os.name == "nt":
        arguments = tuple(args) + (None,) * 3
        _judged_popen.value = (_text(arguments[0]), _text(arguments[2]))


def install_spawn_guard():
    """Install the process-wide spawn guard once; audit hooks cannot be removed."""
    # Imported as both ``file_boundary`` and ``scripts.file_boundary``, this
    # module can load twice. sys holds the installed hook's refusal class, so
    # one hook runs per process and both copies name the class it raises.
    global ExtendedPathSpawnRefused
    installed = getattr(sys, "_openabstractions_spawn_guard", None)
    if installed is not None:
        ExtendedPathSpawnRefused = installed
        return
    sys.addaudithook(_spawn_guard)
    sys._openabstractions_spawn_guard = ExtendedPathSpawnRefused


install_spawn_guard()
