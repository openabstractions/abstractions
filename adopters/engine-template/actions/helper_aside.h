/*
 * helper_aside.h: the deferred custom actions an integration package runs to
 * replace a helper that a running program holds.
 *
 * A running helper's file can be renamed while its image runs, and Windows
 * Installer then writes the new helper in its place. Another program's open
 * handle that lacks delete sharing refuses that rename for as long as it is
 * open. The package moves the old helper aside itself, before
 * RemoveExistingProducts and InstallFiles:
 *
 *   MoveHelperAside     (deferred, elevated) renames <helper> to
 *                       <helper>.aside in the package's own folder. While a
 *                       handle refuses the rename it tries again, up to 60
 *                       seconds; after 2 seconds it ends, by PID, the
 *                       processes whose image is exactly that file. It ends
 *                       no other process. When the rename stays refused it
 *                       fails the installation with one sentence, and the
 *                       rollback leaves the installed version as it was:
 *                       Windows Installer would otherwise write the new file
 *                       only at the next restart and leave the package half
 *                       updated until then.
 *   RestoreHelperAside  (rollback) renames <helper>.aside back when the
 *                       helper's own name is free.
 *   DeleteHelperAside   (commit) deletes <helper>.aside. A file still running
 *                       as an image stays, and the next run of any of these
 *                       actions deletes it.
 *
 * CustomActionData is the helper's file name: letters, digits, '-' and '_',
 * then ".exe". The folder is
 * <Program Files>\OpenAbstractions\integrations\<helper name without .exe>,
 * from the known folder, never from a property or the environment. Every
 * folder on that path and both files are opened without following a link,
 * and a reparse point anywhere refuses the action.
 *
 * An engine package replaces the provider program a running runtime started
 * from its folder with the same steps, under its own names:
 *
 *   MovePackageAside, RestorePackageAside, DeletePackageAside
 *
 * Their CustomActionData is "machine|<path>" or "account|<path>": <path> is
 * the program's path under the installed core's tools folder, one to four
 * names of letters, digits, '.', '-' and '_' separated by '\', the last
 * ending in ".exe". The tools folder is the one the core records in the
 * hive of that scope, the value the package's own search reads:
 * HKLM\Software\OpenAbstractions\Abstraction "tools" for everyone's
 * installation, run elevated, and the same key under HKCU for the account's,
 * run as the account. The tools folder and every folder under it on the path
 * are opened without following a link, as above. These actions never end a
 * process: the runtime retires a provider whose program moved once its open
 * calls end. An aside file that still runs stays until the next run of these
 * actions for the same program deletes it; nothing waits for a restart.
 * MovePackageAside fails the installation as MoveHelperAside does when the
 * program stays held.
 *
 * An extension package (installer/apps/extension.wxs) runs the same three
 * actions as the account, for every program it declares. Its
 * CustomActionData is "extension|<path>[;<path>...]": each <path> is a
 * program's path under the account's
 * %LOCALAPPDATA%\Programs\OpenAbstractions\extensions folder, in the form
 * above. That folder comes from the known folder of the token the action
 * runs with, every folder on its path is checked as for an account
 * integration. Only an action with a person's own rights moves a program;
 * an elevated one fails the installation when a program runs or is held
 * there, as when it stays held, and otherwise lets Windows Installer
 * replace it. The
 * actions of the engine package DLL (OA_ASIDE_PACKAGE_ONLY) know no
 * extension scope. Any scope may list several paths: the move fails at the
 * first program that stays held, and the rollback puts back every program
 * it moved.
 *
 * Because the running program moves aside, Ignore is the right answer to
 * Windows Installer's files-in-use question at InstallValidate, and Setup
 * gives it for these packages (bundle-actions).
 */
#ifndef OA_HELPER_ASIDE_H
#define OA_HELPER_ASIDE_H

/* OA_ASIDE_PACKAGE_ONLY builds the engine package actions alone
 * (installer/apps/package_actions.c): a program that never ends a process
 * needs no image path comparison. */
#ifndef OA_ASIDE_PACKAGE_ONLY
#include <native_windows.h>
#endif
#include <windows.h>
#include <msiquery.h>
#include <shlobj.h>
#include <tlhelp32.h>
#include <wchar.h>

#pragma comment(lib, "shell32.lib")
#pragma comment(lib, "ole32.lib")
#pragma comment(lib, "msi.lib")
#pragma comment(lib, "advapi32.lib")

#define ASIDE_PATH 1024
#define ASIDE_MAX 64

/* 1 when a move ended with the file still at its name and held: the
 * installation fails there. A file that is already gone moved nowhere. */
static int aside_refused(DWORD error)
{
    return error != ERROR_SUCCESS && error != ERROR_FILE_NOT_FOUND && error != ERROR_PATH_NOT_FOUND;
}

/* Fails the installation with one sentence naming the held file. */
static UINT aside_refuse(MSIHANDLE install, const WCHAR *path, DWORD code)
{
    MSIHANDLE record = MsiCreateRecord(2);
    if (record != 0) {
        MsiRecordSetStringW(record, 0, L"Another program keeps [1] open, so it could not be replaced. The installed version stays as it was. (Windows error [2])");
        MsiRecordSetStringW(record, 1, path);
        MsiRecordSetInteger(record, 2, (int)code);
        MsiProcessMessage(install, (INSTALLMESSAGE)(INSTALLMESSAGE_ERROR | MB_OK | MB_ICONWARNING), record);
        MsiCloseHandle(record);
    }
    return ERROR_INSTALL_FAILURE;
}

static void aside_say(MSIHANDLE install, const WCHAR *text, DWORD code)
{
    MSIHANDLE record = MsiCreateRecord(2);
    if (record == 0)
        return;
    MsiRecordSetStringW(record, 0, L"OpenAbstractions helper replacement: [1] ([2])");
    MsiRecordSetStringW(record, 1, text);
    MsiRecordSetInteger(record, 2, (int)code);
    MsiProcessMessage(install, INSTALLMESSAGE_INFO, record);
    MsiCloseHandle(record);
}

#ifndef OA_ASIDE_PACKAGE_ONLY
/* The helper file name from CustomActionData into name, and the folder the
 * package installs it under into root, empty when the data names none.
 * The data is "<integrations folder>|<helper>.exe" or "<helper>.exe".
 * 0 when the name is not plain. */
static int aside_name(MSIHANDLE install, WCHAR *root, WCHAR *name, DWORD size)
{
    WCHAR data[ASIDE_PATH];
    DWORD length = ASIDE_PATH;
    if (MsiGetPropertyW(install, L"CustomActionData", data, &length) != ERROR_SUCCESS)
        return 0;
    WCHAR *bar = wcsrchr(data, L'|');
    root[0] = 0;
    if (bar != NULL) {
        *bar = 0;
        if (wcscpy_s(root, ASIDE_PATH, data) != 0)
            return 0;
    }
    if (wcscpy_s(name, size, bar != NULL ? bar + 1 : data) != 0)
        return 0;
    size_t n = wcslen(name);
    if (n <= 4 || n > 100 || _wcsicmp(name + n - 4, L".exe") != 0)
        return 0;
    for (size_t i = 0; i < n - 4; i++) {
        WCHAR c = name[i];
        if (!((c >= L'a' && c <= L'z') || (c >= L'A' && c <= L'Z') || (c >= L'0' && c <= L'9') || c == L'-' || c == L'_'))
            return 0;
    }
    return 1;
}

#endif

/* 1 when path names an existing directory that is no reparse point. */
static int aside_plain_folder(const WCHAR *path)
{
    HANDLE h = CreateFileW(path, FILE_READ_ATTRIBUTES, FILE_SHARE_READ | FILE_SHARE_WRITE | FILE_SHARE_DELETE, NULL,
                           OPEN_EXISTING, FILE_FLAG_BACKUP_SEMANTICS | FILE_FLAG_OPEN_REPARSE_POINT, NULL);
    if (h == INVALID_HANDLE_VALUE)
        return 0;
    FILE_ATTRIBUTE_TAG_INFO tag;
    int ok = GetFileInformationByHandleEx(h, FileAttributeTagInfo, &tag, sizeof tag) &&
             (tag.FileAttributes & FILE_ATTRIBUTE_DIRECTORY) && !(tag.FileAttributes & FILE_ATTRIBUTE_REPARSE_POINT);
    CloseHandle(h);
    return ok;
}

/* OpenAbstractions' folder under the known Program Files folder into folder;
 * 0 when it is missing or a link. */
static int aside_oa_folder(WCHAR *folder)
{
    PWSTR programs = NULL;
    if (FAILED(SHGetKnownFolderPath(&FOLDERID_ProgramFiles, KF_FLAG_DEFAULT, NULL, &programs)))
        return 0;
    int ok = swprintf(folder, ASIDE_PATH, L"%s\\OpenAbstractions", programs) > 0 && aside_plain_folder(folder);
    CoTaskMemFree(programs);
    return ok;
}

#ifndef OA_ASIDE_PACKAGE_ONLY
/* 1 when every folder on the absolute path folder ("X:\a\b") exists and
 * none of them is a link. */
static int aside_plain_chain(const WCHAR *folder)
{
    WCHAR part[ASIDE_PATH];
    size_t n = wcslen(folder);
    if (n < 4 || n >= ASIDE_PATH || folder[1] != L':' || folder[2] != L'\\')
        return 0;
    for (size_t i = 3; i <= n; i++) {
        if (i < n && folder[i] != L'\\')
            continue;
        if (i == 3 || folder[i - 1] == L'\\' || wcsncpy_s(part, ASIDE_PATH, folder, i) != 0 || !aside_plain_folder(part))
            return 0;
    }
    return 1;
}

/* 1 when the action runs with a person's own rights: its token, the thread's
 * when it impersonates, is neither elevated nor LocalSystem. */
static int aside_own_rights(void)
{
    HANDLE token = NULL;
    if (!OpenThreadToken(GetCurrentThread(), TOKEN_QUERY, TRUE, &token) &&
        !OpenProcessToken(GetCurrentProcess(), TOKEN_QUERY, &token))
        return 0;
    TOKEN_ELEVATION elevation = {0};
    DWORD size = 0;
    BYTE user[SECURITY_MAX_SID_SIZE + sizeof(TOKEN_USER)];
    int ok = GetTokenInformation(token, TokenElevation, &elevation, sizeof elevation, &size) && !elevation.TokenIsElevated &&
             GetTokenInformation(token, TokenUser, user, sizeof user, &size) &&
             !IsWellKnownSid(((TOKEN_USER *)user)->User.Sid, WinLocalSystemSid);
    CloseHandle(token);
    return ok;
}

/* The account's "%LOCALAPPDATA%\Programs\OpenAbstractions\<kind>" folder of
 * the token the action runs with, into folder: kind is integrations or
 * extensions. */
static int aside_account_folder(const WCHAR *kind, WCHAR *folder)
{
    PWSTR programs = NULL;
    if (FAILED(SHGetKnownFolderPath(&FOLDERID_UserProgramFiles, KF_FLAG_DEFAULT, NULL, &programs)))
        return 0;
    int ok = swprintf(folder, ASIDE_PATH, L"%s\\OpenAbstractions\\%s", programs, kind) > 0;
    CoTaskMemFree(programs);
    return ok;
}

/* The integrations folder into folder: the machine one for an empty root or
 * a root that is that folder; else root itself when it is the account's own
 * integrations folder, holds no link on its path, and the action runs with
 * a person's own rights. 0 otherwise. */
static int aside_integrations(const WCHAR *root, WCHAR *folder)
{
    WCHAR given[ASIDE_PATH];
    if (wcscpy_s(given, ASIDE_PATH, root) != 0)
        return 0;
    size_t t = wcslen(given);
    while (t > 3 && given[t - 1] == L'\\')
        given[--t] = 0;
    if (aside_oa_folder(folder) && wcscat_s(folder, ASIDE_PATH, L"\\integrations") == 0 &&
        (given[0] == 0 || oa_native_same_paths(given, folder, TRUE, FALSE)))
        return aside_plain_folder(folder);
    if (given[0] == 0 || !aside_own_rights() || !aside_account_folder(L"integrations", folder) ||
        !oa_native_same_paths(given, folder, TRUE, FALSE) || !aside_plain_chain(given))
        return 0;
    return wcscpy_s(folder, ASIDE_PATH, given) == 0;
}

/* The helper's path and its aside path; 0 when the folder is missing or linked. */
static int aside_paths(const WCHAR *root, const WCHAR *name, WCHAR *helper, WCHAR *aside)
{
    WCHAR folder[ASIDE_PATH];
    int ok = 0;
    size_t stem = wcslen(name) - 4;
    if (aside_integrations(root, folder) &&
        swprintf(helper, ASIDE_PATH, L"%s\\%.*s", folder, (int)stem, name) > 0 && aside_plain_folder(helper) &&
        wcscpy_s(folder, ASIDE_PATH, helper) == 0 &&
        swprintf(helper, ASIDE_PATH, L"%s\\%s", folder, name) > 0 &&
        swprintf(aside, ASIDE_PATH, L"%s\\%s.aside-", folder, name) > 0)
        ok = 1;
    return ok;
}

#endif

/* Opens path for deletion or renaming, not following a link. */
static HANDLE aside_open(const WCHAR *path, DWORD *error)
{
    HANDLE h = CreateFileW(path, DELETE | FILE_READ_ATTRIBUTES, FILE_SHARE_READ | FILE_SHARE_WRITE | FILE_SHARE_DELETE,
                           NULL, OPEN_EXISTING, FILE_FLAG_OPEN_REPARSE_POINT, NULL);
    *error = h == INVALID_HANDLE_VALUE ? GetLastError() : ERROR_SUCCESS;
    if (h == INVALID_HANDLE_VALUE)
        return h;
    FILE_ATTRIBUTE_TAG_INFO tag;
    if (!GetFileInformationByHandleEx(h, FileAttributeTagInfo, &tag, sizeof tag) ||
        (tag.FileAttributes & (FILE_ATTRIBUTE_DIRECTORY | FILE_ATTRIBUTE_REPARSE_POINT))) {
        CloseHandle(h);
        *error = ERROR_CANT_ACCESS_FILE;
        return INVALID_HANDLE_VALUE;
    }
    return h;
}

/* Deletes path; ERROR_SUCCESS when it is gone. */
static DWORD aside_delete(const WCHAR *path)
{
    DWORD error;
    HANDLE h = aside_open(path, &error);
    if (h == INVALID_HANDLE_VALUE)
        return error == ERROR_FILE_NOT_FOUND ? ERROR_SUCCESS : error;
    FILE_DISPOSITION_INFO gone = {TRUE};
    error = SetFileInformationByHandle(h, FileDispositionInfo, &gone, sizeof gone) ? ERROR_SUCCESS : GetLastError();
    CloseHandle(h);
    return error;
}

/* Renames from to to, replacing nothing; ERROR_SUCCESS when it moved. */
static DWORD aside_rename(const WCHAR *from, const WCHAR *to)
{
    DWORD error;
    HANDLE h = aside_open(from, &error);
    if (h == INVALID_HANDLE_VALUE)
        return error;
    size_t length = wcslen(to);
    size_t size = sizeof(FILE_RENAME_INFO) + length * sizeof(WCHAR);
    FILE_RENAME_INFO *info = calloc(1, size);
    if (info == NULL) {
        CloseHandle(h);
        return ERROR_OUTOFMEMORY;
    }
    info->ReplaceIfExists = FALSE;
    info->FileNameLength = (DWORD)(length * sizeof(WCHAR));
    memcpy(info->FileName, to, length * sizeof(WCHAR));
    error = SetFileInformationByHandle(h, FileRenameInfo, info, (DWORD)size) ? ERROR_SUCCESS : GetLastError();
    free(info);
    CloseHandle(h);
    return error;
}

#ifndef OA_ASIDE_PACKAGE_ONLY
/* Ends, by PID, each process whose image is exactly path; returns how many. */
static int aside_end_image(const WCHAR *path)
{
    int ended = 0;
    HANDLE snapshot = CreateToolhelp32Snapshot(TH32CS_SNAPPROCESS, 0);
    if (snapshot == INVALID_HANDLE_VALUE)
        return 0;
    PROCESSENTRY32W entry;
    entry.dwSize = sizeof entry;
    for (BOOL more = Process32FirstW(snapshot, &entry); more; more = Process32NextW(snapshot, &entry)) {
        HANDLE process = OpenProcess(PROCESS_QUERY_LIMITED_INFORMATION | PROCESS_TERMINATE | SYNCHRONIZE, FALSE, entry.th32ProcessID);
        if (process == NULL)
            continue;
        WCHAR image[ASIDE_PATH];
        DWORD size = ASIDE_PATH;
        if (QueryFullProcessImageNameW(process, 0, image, &size) && oa_native_same_paths(image, path, FALSE, FALSE) &&
            TerminateProcess(process, 1)) {
            WaitForSingleObject(process, 5000);
            ended++;
        }
        CloseHandle(process);
    }
    CloseHandle(snapshot);
    return ended;
}
#endif

/* The aside file numbered n under prefix. */
static void aside_numbered(const WCHAR *prefix, int n, WCHAR *path)
{
    swprintf(path, ASIDE_PATH, L"%s%d", prefix, n);
}

/* Deletes every aside file that can go. With later set, one still running is
 * deleted when Windows next starts. Returns the highest number still there. */
static int aside_sweep(const WCHAR *prefix, int later)
{
    int highest = 0;
    for (int n = 1; n <= ASIDE_MAX; n++) {
        WCHAR path[ASIDE_PATH];
        aside_numbered(prefix, n, path);
        if (GetFileAttributesW(path) == INVALID_FILE_ATTRIBUTES)
            continue;
        if (aside_delete(path) == ERROR_SUCCESS)
            continue;
        if (later)
            MoveFileExW(path, NULL, MOVEFILE_DELAY_UNTIL_REBOOT);
        highest = n;
    }
    return highest;
}

/* Moves helper to the next free aside name. While a handle refuses the move
 * it tries again up to 60 seconds; with may_end set it ends every 2 seconds
 * the processes whose image is helper. Returns the last error. */
static DWORD aside_move(const WCHAR *helper, const WCHAR *prefix, int *ended, int may_end)
{
    int next = aside_sweep(prefix, 0) + 1;
    WCHAR aside[ASIDE_PATH];
    if (next > ASIDE_MAX)
        return ERROR_FILE_EXISTS;
    aside_numbered(prefix, next, aside);
    ULONGLONG start = GetTickCount64(), last_end = start;
    *ended = 0;
    for (;;) {
        DWORD error = aside_rename(helper, aside);
        if (error == ERROR_SUCCESS || error == ERROR_FILE_NOT_FOUND || error == ERROR_PATH_NOT_FOUND)
            return error;
        ULONGLONG now = GetTickCount64();
        if (now - start >= 60000 || (error != ERROR_SHARING_VIOLATION && error != ERROR_ACCESS_DENIED))
            return error;
#ifndef OA_ASIDE_PACKAGE_ONLY
        if (may_end && now - last_end >= 2000) {
            *ended += aside_end_image(helper);
            last_end = now;
        }
#else
        (void)may_end;
        (void)last_end;
#endif
        Sleep(200);
    }
}

/* 1 when c may stand in a package path name. */
static int aside_package_char(WCHAR c)
{
    return (c >= L'a' && c <= L'z') || (c >= L'A' && c <= L'Z') || (c >= L'0' && c <= L'9') || c == L'-' || c == L'_' ||
           c == L'.';
}

/* The program's path and its aside prefix for path under tools; 0 when path
 * is not plain or a folder on it is missing or a link. */
static int aside_package_resolve(const WCHAR *path, const WCHAR *tools_in, WCHAR *program, WCHAR *prefix)
{
    size_t n = wcslen(path), names = 1, start = 0;
    if (n <= 4 || n > 300 || _wcsicmp(path + n - 4, L".exe") != 0)
        return 0;
    for (size_t i = 0; i <= n; i++) {
        if (i < n && path[i] != L'\\') {
            if (!aside_package_char(path[i]))
                return 0;
            continue;
        }
        size_t length = i - start;
        if (length == 0 || length > 64 || (length == 1 && path[start] == L'.') ||
            (length == 2 && path[start] == L'.' && path[start + 1] == L'.'))
            return 0;
        if (i < n && ++names > 4)
            return 0;
        start = i + 1;
    }
    WCHAR tools[ASIDE_PATH];
    if (wcscpy_s(tools, ASIDE_PATH, tools_in) != 0)
        return 0;
    size_t t = wcslen(tools);
    while (t > 3 && tools[t - 1] == L'\\')
        tools[--t] = 0;
    /* A drive path only: X:\... */
    if (t < 3 || tools[1] != L':' || tools[2] != L'\\' || !aside_plain_folder(tools))
        return 0;
    WCHAR folder[ASIDE_PATH];
    if (wcscpy_s(folder, ASIDE_PATH, tools) != 0)
        return 0;
    start = 0;
    for (size_t i = 0; i < n; i++) {
        if (path[i] != L'\\')
            continue;
        if (wcscat_s(folder, ASIDE_PATH, L"\\") != 0 || wcsncat_s(folder, ASIDE_PATH, path + start, i - start) != 0 ||
            !aside_plain_folder(folder))
            return 0;
        start = i + 1;
    }
    return swprintf(program, ASIDE_PATH, L"%s\\%s", tools, path) > 0 &&
           swprintf(prefix, ASIDE_PATH, L"%s\\%s.aside-", tools, path) > 0;
}

/* aside_package_resolve for "machine|<path>" or "account|<path>" under tools.
 * A machine package is acted on only in the tools folder under OpenAbstractions'
 * Program Files folder: elsewhere it answers -1 and Windows Installer replaces
 * the files its ordinary way. */
static int aside_package_scoped(const WCHAR *data, const WCHAR *tools, WCHAR *program, WCHAR *prefix)
{
    if (wcsncmp(data, L"machine|", 8) == 0) {
        WCHAR known[ASIDE_PATH], given[ASIDE_PATH];
        if (!aside_oa_folder(known) || wcscat_s(known, ASIDE_PATH, L"\\tools") != 0 ||
            wcscpy_s(given, ASIDE_PATH, tools) != 0)
            return -1;
        size_t t = wcslen(given);
        while (t > 3 && given[t - 1] == L'\\')
            given[--t] = 0;
        if (_wcsicmp(given, known) != 0)
            return -1;
    } else if (wcsncmp(data, L"account|", 8) != 0)
        return 0;
    return aside_package_resolve(data + 8, tools, program, prefix);
}

/* The same from "machine|<path>" or "account|<path>", under the tools folder
 * the core records in that scope's hive, or from "extension|<path>" under the
 * account's extensions folder. An extension path read by an elevated action
 * answers 2: the action may only look at the program, never move it. */
static int aside_package_paths(const WCHAR *data, WCHAR *program, WCHAR *prefix)
{
#ifndef OA_ASIDE_PACKAGE_ONLY
    if (wcsncmp(data, L"extension|", 10) == 0) {
        WCHAR extensions[ASIDE_PATH];
        if (!aside_account_folder(L"extensions", extensions) || !aside_plain_chain(extensions) ||
            !aside_package_resolve(data + 10, extensions, program, prefix))
            return 0;
        return aside_own_rights() ? 1 : 2;
    }
#endif
    HKEY root;
    DWORD view = 0;
    if (wcsncmp(data, L"machine|", 8) == 0) {
        root = HKEY_LOCAL_MACHINE;
        view = RRF_SUBKEY_WOW6464KEY;
    } else if (wcsncmp(data, L"account|", 8) == 0)
        root = HKEY_CURRENT_USER;
    else
        return 0;
    WCHAR tools[ASIDE_PATH];
    DWORD size = sizeof tools - sizeof(WCHAR), type = 0;
    if (RegGetValueW(root, L"Software\\OpenAbstractions\\Abstraction", L"tools", RRF_RT_REG_SZ | view, &type, tools, &size) !=
        ERROR_SUCCESS)
        return 0;
    return aside_package_scoped(data, tools, program, prefix);
}

typedef UINT (*aside_package_step)(MSIHANDLE install, const WCHAR *program, const WCHAR *prefix, int may_move);
typedef int (*aside_package_resolver)(const WCHAR *data, WCHAR *program, WCHAR *prefix);

/* Runs step for each program data names, "<scope>|<path>[;<path>...]", in
 * order, each "<scope>|<path>" resolved by resolve, and returns the first
 * result other than ERROR_SUCCESS. A path that does not resolve is passed
 * over with a log line. */
static UINT aside_package_list(MSIHANDLE install, const WCHAR *data, aside_package_resolver resolve, aside_package_step step)
{
    const WCHAR *bar = wcschr(data, L'|');
    if (bar == NULL) {
        aside_say(install, L"the package program's path is not plain, or a folder on it is missing or is a link", 0);
        return ERROR_SUCCESS;
    }
    int scope = (int)(bar - data + 1);
    for (const WCHAR *item = bar + 1;;) {
        const WCHAR *end = wcschr(item, L';');
        int n = (int)(end != NULL ? end - item : (ptrdiff_t)wcslen(item));
        WCHAR one[ASIDE_PATH], program[ASIDE_PATH], prefix[ASIDE_PATH];
        int found = swprintf(one, ASIDE_PATH, L"%.*s%.*s", scope, data, n, item) > 0 ? resolve(one, program, prefix) : 0;
        if (found < 0)
            aside_say(install, L"the package is outside OpenAbstractions' Program Files folder; Windows Installer replaces it", 0);
        else if (found == 0)
            aside_say(install, L"the package program's path is not plain, or a folder on it is missing or is a link", 0);
        else {
            UINT result = step(install, program, prefix, found == 1);
            if (result != ERROR_SUCCESS)
                return result;
        }
        if (end == NULL)
            return ERROR_SUCCESS;
        item = end + 1;
    }
}

/* aside_package_list over the action's CustomActionData. */
static UINT aside_package_each(MSIHANDLE install, aside_package_step step)
{
    WCHAR data[ASIDE_PATH];
    DWORD length = ASIDE_PATH;
    if (MsiGetPropertyW(install, L"CustomActionData", data, &length) != ERROR_SUCCESS)
        data[0] = 0;
    return aside_package_list(install, data, aside_package_paths, step);
}

#ifndef OA_ASIDE_PACKAGE_ONLY
static int aside_setup(MSIHANDLE install, WCHAR *helper, WCHAR *prefix)
{
    WCHAR root[ASIDE_PATH], name[128];
    if (!aside_name(install, root, name, 128)) {
        aside_say(install, L"the helper's file name is not plain", 0);
        return 0;
    }
    if (!aside_paths(root, name, helper, prefix)) {
        aside_say(install, L"the package folder is missing or is a link", 0);
        return 0;
    }
    return 1;
}

__declspec(dllexport) UINT __stdcall MoveHelperAside(MSIHANDLE install)
{
    WCHAR helper[ASIDE_PATH], prefix[ASIDE_PATH];
    int ended = 0;
    if (!aside_setup(install, helper, prefix))
        return ERROR_SUCCESS;
    DWORD error = aside_move(helper, prefix, &ended, 1);
    if (error == ERROR_SUCCESS)
        aside_say(install, L"the old helper was set aside; processes ended", ended);
    else if (aside_refused(error))
        return aside_refuse(install, helper, error);
    return ERROR_SUCCESS;
}

__declspec(dllexport) UINT __stdcall RestoreHelperAside(MSIHANDLE install)
{
    WCHAR helper[ASIDE_PATH], prefix[ASIDE_PATH], aside[ASIDE_PATH];
    if (!aside_setup(install, helper, prefix) || GetFileAttributesW(helper) != INVALID_FILE_ATTRIBUTES)
        return ERROR_SUCCESS;
    for (int n = ASIDE_MAX; n >= 1; n--) {
        aside_numbered(prefix, n, aside);
        if (GetFileAttributesW(aside) != INVALID_FILE_ATTRIBUTES) {
            aside_rename(aside, helper);
            break;
        }
    }
    return ERROR_SUCCESS;
}

/* After a removal, when helper is gone: removes its empty package folder now,
 * or, while an aside file still waits, when Windows next starts, after that
 * file. A folder that still holds anything else stays. */
static void aside_finish_folder(const WCHAR *helper, int waiting)
{
    WCHAR folder[ASIDE_PATH];
    if (GetFileAttributesW(helper) != INVALID_FILE_ATTRIBUTES || wcscpy_s(folder, ASIDE_PATH, helper) != 0)
        return;
    WCHAR *slash = wcsrchr(folder, L'\\');
    if (slash == NULL)
        return;
    *slash = 0;
    if (!aside_plain_folder(folder))
        return;
    if (waiting)
        MoveFileExW(folder, NULL, MOVEFILE_DELAY_UNTIL_REBOOT);
    else
        RemoveDirectoryW(folder);
}

__declspec(dllexport) UINT __stdcall DeleteHelperAside(MSIHANDLE install)
{
    WCHAR helper[ASIDE_PATH], prefix[ASIDE_PATH];
    if (!aside_setup(install, helper, prefix))
        return ERROR_SUCCESS;
    int waiting = aside_sweep(prefix, 1);
    if (waiting)
        aside_say(install, L"an old helper still runs; Windows deletes it at the next start", 0);
    aside_finish_folder(helper, waiting);
    return ERROR_SUCCESS;
}

#endif

/* 1 when program runs or a process holds it against writing: Windows refuses
 * to open it for writing. The file is opened and closed with nothing written;
 * a missing file runs nowhere. */
static int aside_package_running(const WCHAR *program)
{
    HANDLE h = CreateFileW(program, GENERIC_WRITE, FILE_SHARE_READ | FILE_SHARE_WRITE | FILE_SHARE_DELETE, NULL,
                           OPEN_EXISTING, FILE_FLAG_OPEN_REPARSE_POINT, NULL);
    if (h != INVALID_HANDLE_VALUE) {
        CloseHandle(h);
        return 0;
    }
    DWORD error = GetLastError();
    return error == ERROR_SHARING_VIOLATION || error == ERROR_LOCK_VIOLATION;
}

/* RefusePackageInUse stops an installation of a package in the account's own
 * folder whose provider program runs, before any file is touched. The
 * runtime holds that program against replacement while it serves, so a
 * replacement would leave the root half old and half new. The runtime starts
 * an on-demand provider at its first call, so after a restart the program
 * runs only once a model is used. Its property
 * OaPackageInUseData is "account|<path>" as for the aside actions, and
 * OaPackageTitle names the package in the sentence. */
__declspec(dllexport) UINT __stdcall RefusePackageInUse(MSIHANDLE install)
{
    WCHAR data[400], title[256], program[ASIDE_PATH], prefix[ASIDE_PATH];
    DWORD length = 400, size = 256;
    if (MsiGetPropertyW(install, L"OaPackageInUseData", data, &length) != ERROR_SUCCESS ||
        wcsncmp(data, L"account|", 8) != 0 || aside_package_paths(data, program, prefix) <= 0 ||
        !aside_package_running(program))
        return ERROR_SUCCESS;
    if (MsiGetPropertyW(install, L"OaPackageTitle", title, &size) != ERROR_SUCCESS || title[0] == 0)
        wcscpy_s(title, 256, L"This engine package");
    MSIHANDLE record = MsiCreateRecord(1);
    if (record != 0) {
        MsiRecordSetStringW(record, 0, L"[1] is running. Restart the computer, then run this installer again before you use a model. Nothing was changed.");
        MsiRecordSetStringW(record, 1, title);
        MsiProcessMessage(install, (INSTALLMESSAGE)(INSTALLMESSAGE_ERROR | MB_OK | MB_ICONWARNING), record);
        MsiCloseHandle(record);
    }
    return ERROR_INSTALL_FAILURE;
}

/* An elevated action in the account's own folder moves nothing: a program
 * that runs or is held there fails the installation with the sentence, and
 * the rollback keeps the installed version; one that nothing holds is
 * replaced by Windows Installer at once. */
static UINT aside_package_move(MSIHANDLE install, const WCHAR *program, const WCHAR *prefix, int may_move)
{
    int ended = 0;
    if (!may_move)
        return aside_package_running(program) ? aside_refuse(install, program, ERROR_SHARING_VIOLATION) : ERROR_SUCCESS;
    DWORD error = aside_move(program, prefix, &ended, 0);
    if (error == ERROR_SUCCESS)
        aside_say(install, L"the old package program was set aside; it serves its open calls", 0);
    else if (aside_refused(error))
        return aside_refuse(install, program, error);
    return ERROR_SUCCESS;
}

static UINT aside_package_restore(MSIHANDLE install, const WCHAR *program, const WCHAR *prefix, int may_move)
{
    WCHAR aside[ASIDE_PATH];
    (void)install;
    if (!may_move || GetFileAttributesW(program) != INVALID_FILE_ATTRIBUTES)
        return ERROR_SUCCESS;
    for (int n = ASIDE_MAX; n >= 1; n--) {
        aside_numbered(prefix, n, aside);
        if (GetFileAttributesW(aside) != INVALID_FILE_ATTRIBUTES) {
            aside_rename(aside, program);
            break;
        }
    }
    return ERROR_SUCCESS;
}

static UINT aside_package_delete(MSIHANDLE install, const WCHAR *program, const WCHAR *prefix, int may_move)
{
    (void)program;
    if (may_move && aside_sweep(prefix, 0))
        aside_say(install, L"an old package program still serves its open calls; the next update or removal deletes it", 0);
    return ERROR_SUCCESS;
}

/* The embedded user interface of a package that moves its running programs
 * aside (adopters/engine-template/package/files_in_use.wxi: the package's
 * MsiEmbeddedUI row is its action library, with msidbEmbeddedHandlesBasic and
 * only the files-in-use messages in its filter). Windows Installer's own
 * pages stay: the internal UI level is left as it is, and every other message
 * returns 0, which leaves it to Windows Installer. A double click (full UI) or
 * a basic-UI caller never sees message 1607 or the Restart Manager question:
 * the package moves its running programs aside before it writes a file, and
 * a program that stays held fails the installation with one sentence. A quiet
 * installation asks nothing and never calls this. */
__declspec(dllexport) UINT __stdcall InitializeEmbeddedUI(MSIHANDLE install, LPCWSTR resources, LPDWORD level)
{
    (void)install;
    (void)resources;
    (void)level;
    return ERROR_SUCCESS;
}

__declspec(dllexport) INT __stdcall EmbeddedUIHandler(UINT type, MSIHANDLE record)
{
    (void)record;
    switch (type & 0xFF000000) {
    case INSTALLMESSAGE_FILESINUSE:
        /* Ignore: go on; the move step sets the running program aside. */
        return IDIGNORE;
    case INSTALLMESSAGE_RMFILESINUSE:
        /* No: Restart Manager closes nothing, and Windows Installer sends the
         * files-in-use message, answered above. Ignore here would mark a
         * restart as needed. */
        return IDNO;
    }
    return 0;
}

__declspec(dllexport) DWORD __stdcall ShutdownEmbeddedUI(void)
{
    return 0;
}

__declspec(dllexport) UINT __stdcall MovePackageAside(MSIHANDLE install)
{
    return aside_package_each(install, aside_package_move);
}

__declspec(dllexport) UINT __stdcall RestorePackageAside(MSIHANDLE install)
{
    return aside_package_each(install, aside_package_restore);
}

__declspec(dllexport) UINT __stdcall DeletePackageAside(MSIHANDLE install)
{
    return aside_package_each(install, aside_package_delete);
}

#endif
