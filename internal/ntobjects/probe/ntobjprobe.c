/*
 * ntobjprobe — one flat dump of the NT object manager namespace.
 *
 * Wine keeps the Ob namespace in wineserver's address space: there is no /proc
 * node, no socket that speaks it, and nothing on the host can walk it. So we ask
 * from the inside, with ntdll, and print the answer:
 *
 *   <nt_path>\t<object_type>\t<link_target_or_dash>
 *
 *     \Device                      Directory            -
 *     \??\C:                       SymbolicLink         \??\C:\
 *     \Sessions\1\BaseNamedObjects\Foo   Mutant         -
 *
 * It only opens directories and asks questions: nothing is written to the
 * prefix. Build (both architectures, because a win32 prefix needs the 32-bit
 * probe and a wow64 one can use either):
 *
 *   x86_64-w64-mingw32-gcc -Os -s -o ntobjprobe64.exe ntobjprobe.c -lntdll
 *   i686-w64-mingw32-gcc   -Os -s -o ntobjprobe32.exe ntobjprobe.c -lntdll
 *
 * Output goes to stdout, or to the file named by -o. The file matters because
 * Cellar runs the probe inside a run session, where stdout cannot be captured
 * through unshare and bwrap; the pool path it writes to is bound into the
 * sandbox, so the host reads the answer straight off disk.
 */

#include <windows.h>
#include <stdio.h>

#define MAX_DEPTH 12
#define MAX_OBJECTS 20000
#define BUFFER_SIZE 8192

/* winternl.h's declarations vary between mingw versions, so the few structures
   and entry points we need are declared here instead. */
typedef struct _UNICODE_STRING_LOCAL {
    USHORT Length;
    USHORT MaximumLength;
    PWSTR Buffer;
} UNICODE_STRING_LOCAL;

typedef struct _OBJECT_DIRECTORY_INFORMATION_LOCAL {
    UNICODE_STRING_LOCAL Name;
    UNICODE_STRING_LOCAL TypeName;
} OBJECT_DIRECTORY_INFORMATION_LOCAL;

typedef struct _OBJ_ATTRIBUTES_LOCAL {
    ULONG Length;
    HANDLE RootDirectory;
    UNICODE_STRING_LOCAL *ObjectName;
    ULONG Attributes;
    PVOID SecurityDescriptor;
    PVOID SecurityQualityOfService;
} OBJ_ATTRIBUTES_LOCAL;

__declspec(dllimport) LONG __stdcall NtOpenDirectoryObject(HANDLE *handle, ULONG access,
                                                           OBJ_ATTRIBUTES_LOCAL *attr);
__declspec(dllimport) LONG __stdcall NtQueryDirectoryObject(HANDLE handle, PVOID buffer,
                                                            ULONG length, BOOLEAN single,
                                                            BOOLEAN restart, ULONG *context,
                                                            ULONG *returned);
__declspec(dllimport) LONG __stdcall NtOpenSymbolicLinkObject(HANDLE *handle, ULONG access,
                                                              OBJ_ATTRIBUTES_LOCAL *attr);
__declspec(dllimport) LONG __stdcall NtQuerySymbolicLinkObject(HANDLE handle,
                                                               UNICODE_STRING_LOCAL *target,
                                                               ULONG *returned);

#define DIRECTORY_QUERY 0x0001
#define SYMBOLIC_LINK_QUERY 0x0001
#define OBJ_CASE_INSENSITIVE 0x00000040

static int object_count;

static void to_utf8(const UNICODE_STRING_LOCAL *s, char *out, size_t out_size)
{
    int len;
    if (out_size == 0)
        return;
    len = WideCharToMultiByte(CP_UTF8, 0, s->Buffer, s->Length / sizeof(WCHAR), out,
                              (int)out_size - 1, NULL, NULL);
    if (len < 0)
        len = 0;
    out[len] = '\0';
}

static void to_utf8_w(const WCHAR *text, char *out, size_t out_size)
{
    UNICODE_STRING_LOCAL s;
    s.Length = (USHORT)(wcslen(text) * sizeof(WCHAR));
    s.MaximumLength = s.Length + sizeof(WCHAR);
    s.Buffer = (PWSTR)text;
    to_utf8(&s, out, out_size);
}

static void init_attr(OBJ_ATTRIBUTES_LOCAL *attr, UNICODE_STRING_LOCAL *name, const WCHAR *path)
{
    name->Length = (USHORT)(wcslen(path) * sizeof(WCHAR));
    name->MaximumLength = name->Length + sizeof(WCHAR);
    name->Buffer = (PWSTR)path;

    ZeroMemory(attr, sizeof(*attr));
    attr->Length = sizeof(*attr);
    attr->ObjectName = name;
    attr->Attributes = OBJ_CASE_INSENSITIVE;
}

static HANDLE open_dir(const WCHAR *path)
{
    UNICODE_STRING_LOCAL name;
    OBJ_ATTRIBUTES_LOCAL attr;
    HANDLE handle = NULL;

    init_attr(&attr, &name, path);
    if (NtOpenDirectoryObject(&handle, DIRECTORY_QUERY, &attr) != 0)
        return NULL;
    return handle;
}

/* Symbolic links are the interesting half of the namespace: they are how the
   kernel maps \?? and \Device onto everything else. */
static int link_target(const WCHAR *path, WCHAR *out, size_t out_chars)
{
    UNICODE_STRING_LOCAL name, target;
    OBJ_ATTRIBUTES_LOCAL attr;
    HANDLE handle = NULL;
    WCHAR buffer[2048];
    ULONG returned = 0;

    init_attr(&attr, &name, path);
    if (NtOpenSymbolicLinkObject(&handle, SYMBOLIC_LINK_QUERY, &attr) != 0)
        return 0;

    target.Length = 0;
    target.MaximumLength = sizeof(buffer);
    target.Buffer = buffer;
    if (NtQuerySymbolicLinkObject(handle, &target, &returned) != 0) {
        CloseHandle(handle);
        return 0;
    }
    CloseHandle(handle);

    if (target.Length / sizeof(WCHAR) + 1 > out_chars)
        return 0;
    memcpy(out, buffer, target.Length);
    out[target.Length / sizeof(WCHAR)] = L'\0';
    return 1;
}

static void emit(const WCHAR *path, const char *type, int has_target, const WCHAR *target)
{
    char ascii_path[8192];
    char ascii_target[8192];

    to_utf8_w(path, ascii_path, sizeof(ascii_path));
    if (has_target) {
        to_utf8_w(target, ascii_target, sizeof(ascii_target));
        printf("%s\t%s\t%s\n", ascii_path, type, ascii_target);
    } else {
        printf("%s\t%s\t-\n", ascii_path, type);
    }
}

static void walk(const WCHAR *path, int depth)
{
    HANDLE dir;
    ULONG context = 0;
    BOOLEAN restart = TRUE;

    if (depth > MAX_DEPTH || object_count >= MAX_OBJECTS)
        return;
    dir = open_dir(path);
    if (dir == NULL)
        return;

    emit(path, "Directory", 0, NULL);

    for (;;) {
        char buffer[BUFFER_SIZE];
        OBJECT_DIRECTORY_INFORMATION_LOCAL *info;
        ULONG returned = 0;
        WCHAR child[4096];
        long status;
        char ascii_name[1024];
        char ascii_type[256];

        ZeroMemory(buffer, sizeof(buffer));
        status = NtQueryDirectoryObject(dir, buffer, sizeof(buffer), TRUE, restart, &context,
                                        &returned);
        restart = FALSE;
        if (status != 0) {
            /* STATUS_NO_MORE_ENTRIES, or a buffer too small for one entry. */
            break;
        }

        info = (OBJECT_DIRECTORY_INFORMATION_LOCAL *)buffer;
        to_utf8(&info->Name, ascii_name, sizeof(ascii_name));
        to_utf8(&info->TypeName, ascii_type, sizeof(ascii_type));
        if (ascii_name[0] == '\0')
            break;

        if (path[1] == L'\0')
            _snwprintf(child, 4096, L"\\%hs", ascii_name);
        else
            _snwprintf(child, 4096, L"%s\\%hs", path, ascii_name);

        if (++object_count >= MAX_OBJECTS)
            break;

        if (_stricmp(ascii_type, "Directory") == 0) {
            walk(child, depth + 1);
            continue;
        }
        if (_stricmp(ascii_type, "SymbolicLink") == 0) {
            WCHAR target[2048];
            if (link_target(child, target, 2048))
                emit(child, "SymbolicLink", 1, target);
            else
                emit(child, "SymbolicLink", 0, NULL);
            continue;
        }
        emit(child, ascii_type, 0, NULL);
    }

    CloseHandle(dir);
}

int main(int argc, char **argv)
{
    WCHAR root[2] = {L'\\', L'\0'};
    int i;

    for (i = 1; i + 1 < argc; i++) {
        if (_stricmp(argv[i], "-o") == 0) {
            if (freopen(argv[i + 1], "wb", stdout) == NULL) {
                fprintf(stderr, "ntobjprobe: cannot write %s\n", argv[i + 1]);
                return 2;
            }
            i++;
        }
    }

    walk(root, 0);
    fflush(stdout);
    return 0;
}
