package build

import (
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// The php wrapper written by arvedeploy-toolchain must turn php CLI options
// into ini settings: FrankenPHP's php-cli would otherwise run the first
// option value as the script (Composer calls "php -d k=v ... artisan").
func TestPHPWrapperTranslatesOptions(t *testing.T) {
	script, err := os.ReadFile(filepath.Join(filepath.Dir(helperScriptPath(t)), "arvedeploy-toolchain"))
	if err != nil {
		t.Fatal(err)
	}
	m := regexp.MustCompile(`(?s)\n  cat > "\$tmp/php/bin/php" <<EOF\n.*?\nEOF\n`).Find(script)
	if m == nil {
		t.Fatal("php wrapper heredoc not found")
	}
	dir := t.TempDir()
	fake := filepath.Join(dir, "php", "bin", "frankenphp")
	if err := os.MkdirAll(filepath.Dir(fake), 0o755); err != nil {
		t.Fatal(err)
	}
	writeFake(t, fake, "#!/bin/sh\necho \"ARGS: $*\"\nIFS=:; for d in $PHP_INI_SCAN_DIR; do [ -n \"$d\" ] && cat \"$d\"/*.ini; done\n")
	gen := "set -e\nfinal=" + dir + "/php\nPHP_WRAPPER_MARK=mark\ntmp=" + dir + "/gen\nmkdir -p $tmp/php/bin\n" + string(m)
	if out, err := exec.Command("sh", "-c", gen).CombinedOutput(); err != nil {
		t.Fatalf("generate wrapper: %v: %s", err, out)
	}
	wrapper := filepath.Join(dir, "gen", "php", "bin", "php")
	if err := os.Chmod(wrapper, 0o755); err != nil {
		t.Fatal(err)
	}
	run := func(args ...string) string {
		cmd := exec.Command(wrapper, args...)
		cmd.Env = append(os.Environ(), "TMPDIR="+t.TempDir(), "PHP_INI_SCAN_DIR=")
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("%v: %v: %s", args, err, out)
		}
		return string(out)
	}
	out := run("-d", "allow_url_fopen=1", "-d", "disable_functions=", "-d", "memory_limit=1536M", "artisan", "package:discover", "--ansi")
	if !strings.Contains(out, "ARGS: php-cli artisan package:discover --ansi\n") ||
		!strings.Contains(out, "memory_limit=1536M") || !strings.Contains(out, "allow_url_fopen=1") {
		t.Fatalf("composer-style call not translated:\n%s", out)
	}
	if out := run("artisan", "migrate", "--force"); !strings.HasPrefix(out, "ARGS: php-cli artisan migrate --force\n") {
		t.Fatalf("plain call changed:\n%s", out)
	}
	if out := run("-dfoo=bar", "-r", "echo 1;"); !strings.Contains(out, "ARGS: php-cli -r echo 1;") || !strings.Contains(out, "foo=bar") {
		t.Fatalf("-dkey=value / -r not handled:\n%s", out)
	}
}
