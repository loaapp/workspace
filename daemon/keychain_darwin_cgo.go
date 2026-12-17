//go:build darwin && cgo

package daemon

/*
#cgo LDFLAGS: -framework Security -framework CoreFoundation
#include <Security/Security.h>
#include <CoreFoundation/CoreFoundation.h>
#include <stdlib.h>
#include <string.h>

// SecKeychainOpen is deprecated and has no replacement for naming a keychain
// file; it is used only when a keychain path is given.
#pragma clang diagnostic push
#pragma clang diagnostic ignored "-Wdeprecated-declarations"

// Every item is a generic password of the service ws_service, whose account
// is the secret's name, in the user's default keychain (the login keychain).
// Nothing here prints, and no value is put in an argument or the environment.

static const char *ws_service = "run.loa.workspace";

// ws_scope puts a keychain file into a query: as the one to add to (add), or
// as the whole search list. An empty path leaves the query on the default.
// The caller releases the returned ref, if any, after the query is used.
static OSStatus ws_scope(CFMutableDictionaryRef q, const char *path, int add, SecKeychainRef *kc) {
	*kc = NULL;
	if (path == NULL || path[0] == 0) return errSecSuccess;
	OSStatus st = SecKeychainOpen(path, kc);
	if (st != errSecSuccess) return st;
	if (add) {
		CFDictionarySetValue(q, kSecUseKeychain, *kc);
	} else {
		const void *vals[1] = { *kc };
		CFArrayRef list = CFArrayCreate(NULL, vals, 1, &kCFTypeArrayCallBacks);
		CFDictionarySetValue(q, kSecMatchSearchList, list);
		CFRelease(list);
	}
	return errSecSuccess;
}

static CFMutableDictionaryRef ws_query(const char *account) {
	CFMutableDictionaryRef q = CFDictionaryCreateMutable(NULL, 0, &kCFTypeDictionaryKeyCallBacks, &kCFTypeDictionaryValueCallBacks);
	CFDictionarySetValue(q, kSecClass, kSecClassGenericPassword);
	CFStringRef svc = CFStringCreateWithCString(NULL, ws_service, kCFStringEncodingUTF8);
	CFDictionarySetValue(q, kSecAttrService, svc);
	CFRelease(svc);
	if (account != NULL) {
		CFStringRef acc = CFStringCreateWithCString(NULL, account, kCFStringEncodingUTF8);
		CFDictionarySetValue(q, kSecAttrAccount, acc);
		CFRelease(acc);
	}
	return q;
}

// ws_data is the value as CFData that is zeroed before it is released.
static CFMutableDataRef ws_data(const void *val, size_t n) {
	CFMutableDataRef d = CFDataCreateMutable(NULL, (CFIndex)n);
	CFDataAppendBytes(d, (const UInt8 *)val, (CFIndex)n);
	return d;
}

static void ws_wipe(CFMutableDataRef d) {
	UInt8 *p = CFDataGetMutableBytePtr(d);
	if (p != NULL) {
		volatile UInt8 *v = p;
		for (CFIndex i = 0, n = CFDataGetLength(d); i < n; i++) v[i] = 0;
	}
	CFRelease(d);
}

static OSStatus ws_set(const char *path, const char *account, const void *val, size_t n) {
	CFMutableDataRef data = ws_data(val, n);
	CFMutableDictionaryRef q = ws_query(account);
	CFDictionarySetValue(q, kSecValueData, data);
	SecKeychainRef kc = NULL;
	OSStatus st = ws_scope(q, path, 1, &kc);
	if (st == errSecSuccess) st = SecItemAdd(q, NULL);
	CFRelease(q);
	if (kc != NULL) { CFRelease(kc); kc = NULL; }
	if (st == errSecDuplicateItem) {
		q = ws_query(account);
		st = ws_scope(q, path, 0, &kc);
		if (st != errSecSuccess) { CFRelease(q); ws_wipe(data); return st; }
		CFMutableDictionaryRef upd = CFDictionaryCreateMutable(NULL, 0, &kCFTypeDictionaryKeyCallBacks, &kCFTypeDictionaryValueCallBacks);
		CFDictionarySetValue(upd, kSecValueData, data);
		st = SecItemUpdate(q, upd);
		CFRelease(upd);
		CFRelease(q);
		if (kc != NULL) CFRelease(kc);
	}
	ws_wipe(data);
	return st;
}

// ws_get returns the value in a malloc'd buffer the caller wipes and frees.
static OSStatus ws_get(const char *path, const char *account, char **out, size_t *n) {
	CFMutableDictionaryRef q = ws_query(account);
	CFDictionarySetValue(q, kSecReturnData, kCFBooleanTrue);
	CFDictionarySetValue(q, kSecMatchLimit, kSecMatchLimitOne);
	CFTypeRef res = NULL;
	SecKeychainRef kc = NULL;
	OSStatus st = ws_scope(q, path, 0, &kc);
	if (st == errSecSuccess) st = SecItemCopyMatching(q, &res);
	CFRelease(q);
	if (kc != NULL) CFRelease(kc);
	if (st != errSecSuccess) return st;
	if (res == NULL || CFGetTypeID(res) != CFDataGetTypeID()) {
		if (res != NULL) CFRelease(res);
		return errSecInternalError;
	}
	CFIndex len = CFDataGetLength((CFDataRef)res);
	*out = (char *)malloc((size_t)len + 1);
	if (*out == NULL) { CFRelease(res); return errSecAllocate; }
	memcpy(*out, CFDataGetBytePtr((CFDataRef)res), (size_t)len);
	*n = (size_t)len;
	CFRelease(res);
	return errSecSuccess;
}

static void ws_free(char *p, size_t n) {
	if (p == NULL) return;
	volatile char *v = p;
	for (size_t i = 0; i < n; i++) v[i] = 0;
	free(p);
}

// ws_list returns the accounts, each ended by a NUL, in a malloc'd buffer.
static OSStatus ws_list(const char *path, char **out, size_t *n) {
	CFMutableDictionaryRef q = ws_query(NULL);
	CFDictionarySetValue(q, kSecReturnAttributes, kCFBooleanTrue);
	CFDictionarySetValue(q, kSecMatchLimit, kSecMatchLimitAll);
	CFTypeRef res = NULL;
	SecKeychainRef kc = NULL;
	OSStatus st = ws_scope(q, path, 0, &kc);
	if (st == errSecSuccess) st = SecItemCopyMatching(q, &res);
	CFRelease(q);
	if (kc != NULL) CFRelease(kc);
	*out = NULL; *n = 0;
	if (st == errSecItemNotFound) return errSecSuccess;
	if (st != errSecSuccess) return st;
	if (res == NULL || CFGetTypeID(res) != CFArrayGetTypeID()) {
		if (res != NULL) CFRelease(res);
		return errSecInternalError;
	}
	CFArrayRef arr = (CFArrayRef)res;
	size_t cap = 1, used = 0;
	char *buf = (char *)malloc(cap);
	for (CFIndex i = 0; buf != NULL && i < CFArrayGetCount(arr); i++) {
		CFTypeRef item = CFArrayGetValueAtIndex(arr, i);
		if (CFGetTypeID(item) != CFDictionaryGetTypeID()) continue;
		CFTypeRef acc = CFDictionaryGetValue((CFDictionaryRef)item, kSecAttrAccount);
		if (acc == NULL || CFGetTypeID(acc) != CFStringGetTypeID()) continue;
		CFIndex max = CFStringGetMaximumSizeForEncoding(CFStringGetLength((CFStringRef)acc), kCFStringEncodingUTF8) + 1;
		char *tmp = (char *)malloc((size_t)max);
		if (tmp == NULL) continue;
		if (CFStringGetCString((CFStringRef)acc, tmp, max, kCFStringEncodingUTF8)) {
			size_t l = strlen(tmp) + 1;
			char *grown = (char *)realloc(buf, used + l + 1);
			if (grown != NULL) { buf = grown; memcpy(buf + used, tmp, l); used += l; }
		}
		free(tmp);
	}
	CFRelease(res);
	if (buf == NULL) return errSecAllocate;
	*out = buf; *n = used;
	return errSecSuccess;
}

static OSStatus ws_remove(const char *path, const char *account) {
	CFMutableDictionaryRef q = ws_query(account);
	SecKeychainRef kc = NULL;
	OSStatus st = ws_scope(q, path, 0, &kc);
	if (st == errSecSuccess) st = SecItemDelete(q);
	CFRelease(q);
	if (kc != NULL) CFRelease(kc);
	return st;
}

// ws_message is the system's text for a status, in buf.
static void ws_message(OSStatus st, char *buf, size_t n) {
	buf[0] = 0;
	CFStringRef m = SecCopyErrorMessageString(st, NULL);
	if (m == NULL) return;
	if (!CFStringGetCString(m, buf, (CFIndex)n, kCFStringEncodingUTF8)) buf[0] = 0;
	CFRelease(m);
}

#pragma clang diagnostic pop
*/
import "C"

import (
	"fmt"
	"sort"
	"unsafe"
)

const keychainBuilt = true

// ErrKeychainUnavailable is the login keychain that cannot be used just now:
// it is locked, or there is none, or no one can answer its prompt. Match it
// with errors.Is.
var ErrKeychainUnavailable = errKeychainUnavailable

// KeychainSecrets keeps each secret as a generic password item of the
// service KeychainService in the user's login keychain, the account its name.
// It calls the Security framework; the `security` command is never run, and a
// value is in no argument, no environment variable, no log and no error.
type KeychainSecrets struct {
	// path is a keychain file to use instead of the default, for a test or an
	// embedder with no login session. It is not a configuration key: the
	// product uses the login keychain.
	path string
}

func openKeychain() SecretSource { return KeychainSecrets{} }

// KeychainSecretsAt is the keychain source over the keychain file at path,
// where an item is added and where every query looks, instead of the default.
// An empty path is the default, as the configuration's keychain source is.
func KeychainSecretsAt(path string) KeychainSecrets { return KeychainSecrets{path: path} }

// scope is the keychain file as a C string the caller frees; nil for the default.
func (k KeychainSecrets) scope() *C.char {
	if k.path == "" {
		return nil
	}
	return C.CString(k.path)
}

// the statuses the advice below is for
const (
	statusUserCanceled          = -128
	statusAuthFailed            = -25293
	statusNoDefaultKeychain     = -25307
	statusInteractionNotAllowed = -25308
	statusItemNotFound          = -25300
)

// keychainError says what failed, in the system's words, and what to do. It
// holds no value.
func keychainError(op, name string, st C.OSStatus) error {
	var buf [256]C.char
	C.ws_message(st, &buf[0], C.size_t(len(buf)))
	text := C.GoString(&buf[0])
	if text == "" {
		text = "no text from the system"
	}
	what := fmt.Sprintf("the macOS keychain could not %s %s: %s (OSStatus %d)", op, name, text, int32(st))
	switch int32(st) {
	case statusInteractionNotAllowed, statusNoDefaultKeychain:
		return fmt.Errorf("%s. The login keychain is locked, or there is none, or no one is logged in to answer it. Unlock it as this user (Keychain Access, or log in at the Mac), or use secrets.source: file: %w", what, ErrKeychainUnavailable)
	case statusUserCanceled, statusAuthFailed:
		return fmt.Errorf("%s. Access was not allowed. Run the command again and choose Always Allow in the keychain's prompt, or use secrets.source: file: %w", what, ErrKeychainUnavailable)
	}
	return fmt.Errorf("%s. Check the login keychain in Keychain Access, or use secrets.source: file", what)
}

// Get reads a secret. One that is not there is ErrSecretNotSet. The first
// read by a binary that did not write the item may make the keychain ask the
// person to allow it.
func (k KeychainSecrets) Get(name string) (string, error) {
	if err := checkSecretName(name); err != nil {
		return "", err
	}
	acc := C.CString(name)
	defer C.free(unsafe.Pointer(acc))
	path := k.scope()
	defer C.free(unsafe.Pointer(path))
	var out *C.char
	var n C.size_t
	st := C.ws_get(path, acc, &out, &n)
	if int32(st) == statusItemNotFound {
		return "", fmt.Errorf("%w: %s", ErrSecretNotSet, name)
	}
	if st != 0 {
		return "", keychainError("read", name, st)
	}
	defer C.ws_free(out, n)
	raw := C.GoBytes(unsafe.Pointer(out), C.int(n))
	text := string(raw)
	for i := range raw {
		raw[i] = 0
	}
	if err := checkSecretValue(text); err != nil {
		return "", fmt.Errorf("the keychain's item %s is not a secret's value: %w. Set it again with `workspace secret set`", name, err)
	}
	return text, nil
}

// Set adds the secret as an item, or replaces the value of the one that is
// there.
func (k KeychainSecrets) Set(name, value string) error {
	if err := checkSecretName(name); err != nil {
		return err
	}
	if err := checkSecretValue(value); err != nil {
		return err
	}
	acc := C.CString(name)
	defer C.free(unsafe.Pointer(acc))
	b := []byte(value)
	defer func() {
		for i := range b {
			b[i] = 0
		}
	}()
	path := k.scope()
	defer C.free(unsafe.Pointer(path))
	if st := C.ws_set(path, acc, unsafe.Pointer(&b[0]), C.size_t(len(b))); st != 0 {
		return keychainError("write", name, st)
	}
	return nil
}

// List is the names of the secrets that are set, sorted. It asks for the
// items' attributes and never for a value, so it prompts for nothing.
func (k KeychainSecrets) List() ([]string, error) {
	path := k.scope()
	defer C.free(unsafe.Pointer(path))
	var out *C.char
	var n C.size_t
	if st := C.ws_list(path, &out, &n); st != 0 {
		return nil, keychainError("list", "its secrets", st)
	}
	names := []string{}
	if out == nil {
		return names, nil
	}
	defer C.free(unsafe.Pointer(out))
	raw := C.GoBytes(unsafe.Pointer(out), C.int(n))
	start := 0
	for i, c := range raw {
		if c == 0 {
			if s := string(raw[start:i]); ValidSecretName(s) == nil {
				names = append(names, s)
			}
			start = i + 1
		}
	}
	sort.Strings(names)
	return names, nil
}

// Remove deletes a secret. One that is not there is ErrSecretNotSet.
func (k KeychainSecrets) Remove(name string) error {
	if err := checkSecretName(name); err != nil {
		return err
	}
	acc := C.CString(name)
	defer C.free(unsafe.Pointer(acc))
	path := k.scope()
	defer C.free(unsafe.Pointer(path))
	switch st := C.ws_remove(path, acc); {
	case int32(st) == statusItemNotFound:
		return fmt.Errorf("%w: %s", ErrSecretNotSet, name)
	case st != 0:
		return keychainError("remove", name, st)
	}
	return nil
}

var _ SecretSource = KeychainSecrets{}
