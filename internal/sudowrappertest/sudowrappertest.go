// Package sudowrappertest reproduces, for tests, an EL8 login whose
// /etc/bashrc enables gcc-toolset-9: the toolset's sudo wrapper comes first
// on PATH, ahead of the real sudo and scl it hands on to. The installers run
// privileged commands through /usr/bin/sudo by absolute path because of this
// wrapper; tests use the fixture to show what PATH's sudo does to them.
package sudowrappertest

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
)

// toolsetSudoWrapper is the sudo that gcc-toolset-9-runtime installs as
// /opt/rh/gcc-toolset-9/root/usr/bin/sudo on EL8. It is the packaged script
// with two substitutions only: it execs $GWKS_REAL_SUDO instead of
// /usr/bin/sudo, and it logs its arguments. Like the original it empties
// every argument that contains a single quote, and hands the rest to
// `scl enable` as one string.
const toolsetSudoWrapper = `#! /bin/bash
printf '%s\n' "$*" >> "$GWKS_WRAPPER_LOG"
# Emulate /usr/bin/sudo, so that SCL environment variables
# are passed through via an /usr/bin/env wrapper.
cmd_started=false
is_option_param_next=false
for arg in "$@"
do
   case "$arg" in
    *\'*)
      arg= ;;
   esac
   if [ "$cmd_started" = true ]; then
       cmd_options="$cmd_options '$arg'"
   elif [ "$is_option_param_next" = true ]; then
       sudo_options="$sudo_options $arg"
       is_option_param_next=false
   elif [[ $arg == -* ]]; then
       sudo_options="$sudo_options $arg"
       case "$arg" in
        # all the options that take a parameter
        "-g" | "-h" | "-p" | "-u" | "-U" | "-C" | "-s" | "-r" | "-t" | "-T")
          is_option_param_next=true
        ;;
       esac
   elif [[ $arg == *=* ]]; then
       sudo_options="$sudo_options $arg"
   else
       cmd_options="$cmd_options '$arg'"
       cmd_started=true
   fi
done
if [ "$sudo_options" == "" ]; then
    sudo_options="-E"
fi
exec "$GWKS_REAL_SUDO" $sudo_options LD_LIBRARY_PATH=$LD_LIBRARY_PATH PATH=$PATH scl enable gcc-toolset-9 "$cmd_options"
`

// realSudoStandIn stands for /usr/bin/sudo for the test account: it parses
// its options as sudo does (the ones that take a value consume it; with -S it
// reads the password line from stdin and accepts any), takes VAR=value
// arguments as environment and runs the command as the same account. It logs
// the first argument of each call.
const realSudoStandIn = `#!/bin/sh
printf '%s\n' "$1" >> "$GWKS_REAL_SUDO_LOG"
while test "$#" -gt 0; do
  case "$1" in
    -S) IFS= read -r gwks_password || :; shift ;;
    -p|-u|-g|-h|-C|-D|-R|-r|-T|-t|-U) shift 2 ;;
    --) shift; break ;;
    -*) shift ;;
    *) break ;;
  esac
done
exec env "$@"
`

// sclStandIn stands for scl: `scl enable COLLECTION COMMAND` runs COMMAND,
// one string, through a shell.
const sclStandIn = `#!/bin/sh
test "$1" = enable || exit 64
exec /bin/sh -c "$3"
`

// Host is the fixture: Wrapper is the sudo first on PATH, Real the stand-in
// for /usr/bin/sudo; each logs its calls.
type Host struct {
	Wrapper, Real, WrapperLog, RealLog string
}

// Install puts the wrapper first on PATH for the rest of the test (with
// t.Setenv, so the test must not be parallel), the real sudo and scl after it.
func Install(t testing.TB) Host {
	t.Helper()
	if _, err := exec.LookPath("bash"); err != nil {
		t.Fatalf("the wrapper fixture needs bash: %v", err)
	}
	toolset, system := t.TempDir(), t.TempDir()
	h := Host{Wrapper: filepath.Join(toolset, "sudo"), Real: filepath.Join(system, "sudo"), WrapperLog: filepath.Join(system, "wrapper.log"), RealLog: filepath.Join(system, "real.log")}
	for path, script := range map[string]string{h.Wrapper: toolsetSudoWrapper, h.Real: realSudoStandIn, filepath.Join(system, "scl"): sclStandIn} {
		if err := os.WriteFile(path, []byte(script), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("PATH", toolset+":"+system+":/usr/bin:/bin")
	t.Setenv("GWKS_REAL_SUDO", h.Real)
	t.Setenv("GWKS_WRAPPER_LOG", h.WrapperLog)
	t.Setenv("GWKS_REAL_SUDO_LOG", h.RealLog)
	return h
}

// Calls is what log (WrapperLog or RealLog) recorded, one line per call.
func (h Host) Calls(t testing.TB, log string) string {
	t.Helper()
	raw, err := os.ReadFile(log)
	if errors.Is(err, os.ErrNotExist) {
		return ""
	}
	if err != nil {
		t.Fatal(err)
	}
	return string(raw)
}
