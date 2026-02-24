/*
 * runtime.c – English-SQL runtime helper library.
 * All functions are static and inline-friendly.
 * Only C11 standard library headers are used (stdio, stdlib, string,
 * unistd, dirent, sys/stat, errno).
 *
 * NOTE: This file is compiled together with the generated out.c.
 * The compiler driver invokes: gcc -O3 out.c runtime.c -o program
 */

#include <stdio.h>
#include <stdlib.h>
#include <string.h>
#include <errno.h>

#ifdef _WIN32
#  include <windows.h>
#  include <io.h>
#  include <direct.h>
#  define RT_UNLINK(p)      _unlink(p)
#  define RT_RMDIR(p)       _rmdir(p)
#  define RT_MKDIR(p)       _mkdir(p)
/* EXDEV is not always defined under MSVC/MinGW – define a fallback. */
#  ifndef EXDEV
#    define EXDEV 18
#  endif
#else
#  include <unistd.h>
#  include <dirent.h>
#  include <sys/stat.h>
#  define RT_UNLINK(p)      unlink(p)
#  define RT_RMDIR(p)       rmdir(p)
#  define RT_MKDIR(p)       mkdir((p), 0755)
#endif

/* Buffer size for file copy operations – 64 KiB fits in L1 cache. */
#define RT_BUF_SIZE 65536

/* rt_copy_file – copies src to dst byte-for-byte.
   Returns 0 on success, -1 on error. */
static int rt_copy_file(const char *src, const char *dst) {
    char buf[RT_BUF_SIZE];
    FILE *in  = fopen(src, "rb");
    if (!in) {
        fprintf(stderr, "rt_copy_file: open(%s): %s\n", src, strerror(errno));
        return -1;
    }
    FILE *out = fopen(dst, "wb");
    if (!out) {
        fclose(in);
        fprintf(stderr, "rt_copy_file: create(%s): %s\n", dst, strerror(errno));
        return -1;
    }
    size_t n;
    while ((n = fread(buf, 1, sizeof(buf), in)) > 0) {
        fwrite(buf, 1, n, out);
    }
    fclose(in);
    fclose(out);
    return 0;
}

/* rt_move_file – renames src to dst; falls back to copy+unlink across devices.
   Returns 0 on success, -1 on error. */
static int rt_move_file(const char *src, const char *dst) {
    if (rename(src, dst) == 0) return 0;
    if (errno != EXDEV) {
        fprintf(stderr, "rt_move_file: rename(%s→%s): %s\n", src, dst, strerror(errno));
        return -1;
    }
    /* Cross-device move */
    if (rt_copy_file(src, dst) != 0) return -1;
    if (RT_UNLINK(src) != 0) {
        fprintf(stderr, "rt_move_file: unlink(%s): %s\n", src, strerror(errno));
        return -1;
    }
    return 0;
}

/* rt_delete_path – removes a single file or empty directory.
   Returns 0 on success, -1 on error. */
static int rt_delete_path(const char *path) {
    if (RT_UNLINK(path) == 0) return 0;
#ifdef EISDIR
    if (errno == EISDIR) return RT_RMDIR(path);
#endif
    fprintf(stderr, "rt_delete_path(%s): %s\n", path, strerror(errno));
    return -1;
}

/* rt_ensure_dir – creates path and all parent directories (mkdir -p).
   Returns 0 if dir already exists or was created successfully. */
static int rt_ensure_dir(const char *path) {
    char tmp[4096];
    snprintf(tmp, sizeof(tmp), "%s", path);
    int len = (int)strlen(tmp);
    if (len > 1 && tmp[len - 1] == '/') tmp[len - 1] = '\0';
    for (char *p = tmp + 1; *p; p++) {
        if (*p == '/' || *p == '\\') {
            *p = '\0';
            RT_MKDIR(tmp);
            *p = '/';
        }
    }
    if (RT_MKDIR(tmp) != 0 && errno != EEXIST) {
        fprintf(stderr, "rt_ensure_dir(%s): %s\n", path, strerror(errno));
        return -1;
    }
    return 0;
}

/* rt_list_dir – prints every non-hidden entry in dir to stdout.
   Returns the number of entries printed, or -1 on error. */
static int rt_list_dir(const char *path) {
#ifdef _WIN32
    char pattern[4096];
    snprintf(pattern, sizeof(pattern), "%s\\*", path);
    WIN32_FIND_DATAA fd;
    HANDLE h = FindFirstFileA(pattern, &fd);
    if (h == INVALID_HANDLE_VALUE) {
        fprintf(stderr, "rt_list_dir(%s): cannot open\n", path);
        return -1;
    }
    int count = 0;
    do {
        if (fd.cFileName[0] == '.') continue;
        printf("%s\n", fd.cFileName);
        count++;
    } while (FindNextFileA(h, &fd));
    FindClose(h);
    return count;
#else
    DIR *d = opendir(path);
    if (!d) {
        fprintf(stderr, "rt_list_dir(%s): %s\n", path, strerror(errno));
        return -1;
    }
    struct dirent *entry;
    int count = 0;
    while ((entry = readdir(d)) != NULL) {
        if (entry->d_name[0] == '.') continue;
        printf("%s\n", entry->d_name);
        count++;
    }
    closedir(d);
    return count;
#endif
}

/* rt_file_exists – returns 1 if path is an existing regular file, 0 otherwise. */
static int rt_file_exists(const char *path) {
#ifdef _WIN32
    DWORD attr = GetFileAttributesA(path);
    return attr != INVALID_FILE_ATTRIBUTES && !(attr & FILE_ATTRIBUTE_DIRECTORY);
#else
    struct stat st;
    return stat(path, &st) == 0 && S_ISREG(st.st_mode);
#endif
}

/* rt_dir_exists – returns 1 if path is an existing directory, 0 otherwise. */
static int rt_dir_exists(const char *path) {
#ifdef _WIN32
    DWORD attr = GetFileAttributesA(path);
    return attr != INVALID_FILE_ATTRIBUTES && (attr & FILE_ATTRIBUTE_DIRECTORY);
#else
    struct stat st;
    return stat(path, &st) == 0 && S_ISDIR(st.st_mode);
#endif
}
