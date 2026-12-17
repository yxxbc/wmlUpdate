package adapter

import (
	"os"
	"runtime"
	"sort"
	"strings"
)

// BaselineEnv builds a minimal, non-secret environment for an adapter process.
// The host environment is intentionally not inherited wholesale so tokens such
// as GITHUB_TOKEN and WML_UPDATE_TOKEN cannot leak to an adapter by default.
func BaselineEnv(extra map[string]string) []string {
	env := map[string]string{}
	if runtime.GOOS == "windows" {
		systemRoot := os.Getenv("SystemRoot")
		if systemRoot == "" {
			systemRoot = `C:\Windows`
		}
		env["SystemRoot"] = systemRoot
		env["windir"] = systemRoot
		env["ComSpec"] = os.Getenv("ComSpec")
		if env["ComSpec"] == "" {
			env["ComSpec"] = systemRoot + `\System32\cmd.exe`
		}
		env["PATH"] = systemRoot + `\System32;` + systemRoot + `;` + systemRoot + `\System32\Wbem`
		for _, name := range []string{
			"PATHEXT", "USERPROFILE", "HOMEDRIVE", "HOMEPATH", "APPDATA", "LOCALAPPDATA",
			"TEMP", "TMP", "ProgramFiles", "ProgramFiles(x86)", "CommonProgramFiles",
			"CommonProgramW6432", "NUMBER_OF_PROCESSORS", "PROCESSOR_ARCHITECTURE", "OS",
		} {
			if v, ok := os.LookupEnv(name); ok && v != "" {
				env[name] = v
			}
		}
	} else {
		env["PATH"] = "/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin"
		for _, name := range []string{
			"HOME", "USER", "LOGNAME", "LANG", "LC_ALL", "LC_CTYPE", "TMPDIR",
			"XDG_RUNTIME_DIR", "XDG_CONFIG_HOME", "XDG_DATA_HOME", "XDG_CACHE_HOME",
			"XDG_STATE_HOME", "DBUS_SESSION_BUS_ADDRESS",
		} {
			if v, ok := os.LookupEnv(name); ok && v != "" {
				env[name] = v
			}
		}
	}
	for k, v := range extra {
		env[k] = v
	}
	keys := make([]string, 0, len(env))
	for k, v := range env {
		if k == "" || strings.ContainsAny(k, "=\x00") || strings.ContainsAny(v, "\x00") {
			continue
		}
		keys = append(keys, k)
	}
	sort.Strings(keys)
	out := make([]string, 0, len(keys))
	for _, k := range keys {
		out = append(out, k+"="+env[k])
	}
	return out
}
