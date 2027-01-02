package bash

import (
	"strings"
	"testing"
	"unicode/utf8"
)

func TestFileWriteGuard(t *testing.T) {
	tests := []struct {
		name    string
		command string
		blocked bool // true if guard should return non-empty error
	}{
		// --- Allowed commands ---
		{name: "simple build", command: "go build ./...", blocked: false},
		{name: "run tests", command: "go test ./...", blocked: false},
		{name: "gofmt check", command: "gofmt -l .", blocked: false},
		{name: "pipe", command: "go test ./... | head -20", blocked: false},
		{name: "echo no redirect", command: "echo hello", blocked: false},
		{name: "stderr to stdout", command: "go build ./... 2>&1", blocked: false},
		{name: "stdout to devnull", command: "go build ./... > /dev/null", blocked: false},
		{name: "stderr to devnull", command: "go test ./... 2>/dev/null", blocked: false},
		{name: "both to devnull", command: "cmd > /dev/null 2>&1", blocked: false},
		{name: "redirect to dev stdout", command: "echo test > /dev/stdout", blocked: false},
		{name: "redirect to dev stderr", command: "echo test > /dev/stderr", blocked: false},
		{name: "redirect to tmp", command: "go test -v ./... > /tmp/test-output.log", blocked: false},
		{name: "redirect to quoted tmp", command: `go test -v ./... > "/tmp/test-output.log"`, blocked: false},
		{name: "redirect to TMPDIR", command: "go test -v > $TMPDIR/out.log", blocked: true},
		{name: "tee to devnull", command: "go test ./... | tee /dev/null", blocked: false},
		{name: "tee to tmp", command: "go test ./... | tee /tmp/out.log", blocked: false},
		{name: "process substitution", command: "diff <(cmd1) <(cmd2)", blocked: false},
		{name: "output process substitution", command: "cmd > >(tee /dev/null)", blocked: false},
		{name: "git diff", command: "git diff HEAD~1", blocked: false},
		{name: "make target", command: "make build", blocked: false},
		{name: "fd redirect devfd", command: "cmd > /dev/fd/1", blocked: false},

		// --- Blocked commands ---
		{name: "redirect to file", command: "echo hello > file.txt", blocked: true},
		{name: "append to file", command: "echo hello >> file.txt", blocked: true},
		{name: "head to file", command: "head -n -1 tui_view.go > /tmp_view.go", blocked: true},
		{name: "cat heredoc to file", command: "cat << EOF > main.go", blocked: true},
		{name: "redirect to go file", command: "gofmt -w . > output.go", blocked: true},
		{name: "sed in-place", command: "sed -i 's/old/new/' file.go", blocked: true},
		{name: "sed in-place backup", command: "sed -i.bak 's/old/new/' file.go", blocked: true},
		{name: "sed in-place backup no dot", command: "sed -ibak 's/old/new/' file.go", blocked: true},
		{name: "perl in-place", command: "perl -i -pe 's/old/new/' file.go", blocked: true},
		{name: "perl combined -pi", command: "perl -pi -e 's/old/new/' file.go", blocked: true},
		{name: "perl combined -ip", command: "perl -ip -e 's/old/new/' file.go", blocked: true},
		{name: "perl -0777pi", command: "perl -0777pi -e 's/old/new/' file.go", blocked: true},
		{name: "sed with flags then -i", command: "sed -E -i 's/old/new/' file.go", blocked: true},
		{name: "sed combined -ni", command: "sed -ni 's/old/new/p' file.go", blocked: true},
		{name: "sed --in-place", command: "sed --in-place 's/old/new/' file.go", blocked: true},
		{name: "tee to project file", command: "echo test | tee output.log", blocked: true},
		{name: "tee append to file", command: "echo test | tee -a build.log", blocked: true},
		{name: "redirect to relative path", command: "ls > listing.txt", blocked: true},
		{name: "redirect to subdir", command: "echo test > src/file.go", blocked: true},
		{name: "clobber redirect", command: "echo test >| file.txt", blocked: true},
		{name: "clobber no space", command: "echo test >|file.txt", blocked: true},

		// --- Heuristic catches these despite indirect intent ---
		{name: "sed with command sub containing -i", command: "sed $(echo -i) 's/x/y/' file.go", blocked: true},
		{name: "redirect to variable", command: "f=file.go; echo x > $f", blocked: true},

		{name: "tee safe then unsafe", command: "cmd | tee /dev/null file2.go", blocked: true},
		{name: "second tee", command: "echo x | tee /tmp/a; echo y | tee main.go", blocked: true},
		{name: "tee after a redirect", command: "tee /tmp/a 2>&1 >/dev/null main.go", blocked: true},
		{name: "tee after input", command: "tee /tmp/a <in main.go", blocked: true},
		{name: "tee on a continued line", command: "tee /tmp/a \\\n main.go", blocked: true},
		{name: "tee long option", command: "tee --append main.go", blocked: true},
		{name: "tee after options end", command: "tee -- /tmp/a -x", blocked: true},
		{name: "tee past a quoted separator", command: `tee "/tmp/a;b" main.go`, blocked: true},
		{name: "tee past an escaped separator", command: `tee /tmp/a\; main.go`, blocked: true},
		{name: "tee in a substitution", command: "cmd > >(tee main.go)", blocked: true},
		{name: "both streams to file", command: "echo x >&main.go", blocked: true},
		{name: "both streams to file, blank", command: "echo x >& main.go", blocked: true},
		{name: "both streams to a digit name", command: "echo x >&1file", blocked: true},
		{name: "both streams to variable", command: "echo x >&$f", blocked: true},
		{name: "both streams, other form", command: "echo x &>main.go", blocked: true},
		{name: "tmp parent", command: "echo x > /tmp/../home/me/main.go", blocked: true},
		{name: "dev parent", command: "echo x > /dev/../home/me/main.go", blocked: true},
		{name: "tmp ends in parent", command: "echo x | tee /tmp/a/..", blocked: true},
		{name: "quoted parent", command: `echo x > /tmp/"."./main.go`, blocked: true},
		{name: "braced parent", command: "echo x | tee /tmp/{../main.go,a}", blocked: true},
		{name: "parent after a quoted blank", command: `echo x > "/tmp/a b/../../main.go"`, blocked: true},
		{name: "second redirect joined", command: "echo x 2>/dev/null>main.go", blocked: true},
		{name: "tee after a substitution", command: "echo a | tee /tmp/run-$(date +%s).log results.txt", blocked: true},
		{name: "tee after backticks", command: "echo a | tee /tmp/run-`date +%s`.log results.txt", blocked: true},
		{name: "tee option with a variable", command: `echo a | tee -a$IFS"main.go"`, blocked: true},
		{name: "both streams, tmp parent", command: "echo x >& /tmp/../main.go", blocked: true},
		{name: "redirect after quotes", command: `sh -c "a > /tmp/a"; echo x > "main.go"`, blocked: true},
		{name: "redirect after backticks", command: "x=`a > /tmp/a`; echo y > main.go; z=`date`", blocked: true},
		{name: "tee after a quoted angle", command: "cut -d'<' -f1 in.html | tee out.txt && echo 'done'", blocked: true},
		{name: "tee quoted after a quoted angle", command: "cut -d'<' -f1 in | tee 'my file.go'", blocked: true},
		{name: "tee in a quoted input", command: `bash <<< "go list ./... | tee pkgs.txt"`, blocked: true},
		{name: "tee in a loop's input", command: `while read p; do :; done <<< "$(go list ./... | tee pkgs.txt)"`, blocked: true},
		{name: "redirect in a substitution", command: "cmd > /tmp/$(echo x > main.go).log", blocked: true},
		{name: "tee in a quoted substitution", command: `cmd > "/tmp/$(echo x | tee main.go).log"`, blocked: true},
		{name: "tee in a redirect's substitution", command: "echo x > /dev/null$(tee main.go)", blocked: true},
		{name: "tee in an input's backticks", command: "cat <`tee main.go`", blocked: true},
		{name: "tee in a quoted input's substitution", command: `cat <<< "$(tee main.go)"`, blocked: true},
		{name: "digit then a quoted name", command: `echo x >&1"main.go"`, blocked: true},
		{name: "digit then a comma", command: "echo x >&1,main.go", blocked: true},
		{name: "digit then a substitution", command: "echo x >&2$(echo 026-notes.md)", blocked: true},
		{name: "digit then an unquoted escape", command: `echo x >&1\n/../main.go`, blocked: true},
		{name: "digit then an escaped name", command: `echo x >&1\nfoo.go`, blocked: true},
		{name: "digit then an escape and a path, quoted", command: `sh -c 'echo x >&1\n/../main.go'`, blocked: true},
		{name: "digit then a quote that opens", command: `echo x >&1' /../main.go'`, blocked: true},
		{name: "digit then an inner quote that opens", command: `sh -c 'echo x >&1" /../main.go"'`, blocked: true},
		{name: "literal backslash", command: `echo x > '\/tmp/victim'`, blocked: true},
		{name: "tee to a literal backslash", command: `echo x | tee '\/tmp/victim'`, blocked: true},
		{name: "literal backslash, nested", command: `sh -c "echo x > '\/tmp/victim'"`, blocked: true},
		{name: "escaped quote in the name", command: `echo x > \"/tmp/victim`, blocked: true},
		{name: "literal quote in the name", command: `echo x > "\"/tmp/victim"`, blocked: true},
		{name: "quote that opens in the name", command: `echo x > /tmp/a"b c/../../main.go"`, blocked: true},
		{name: "tee to a quote that opens", command: `echo x | tee /tmp/a' /../../main.go'`, blocked: true},
		{name: "variable part", command: "D=..; echo x > /tmp/$D/home/me/main.go", blocked: true},
		{name: "variable name", command: "D=../home/me/main; echo x > /tmp/$D.go", blocked: true},
		{name: "tee to a variable part", command: `D=..; echo x | tee "/tmp/${D}/main.go"`, blocked: true},
		{name: "variable in dev", command: "D=..; echo x > /dev/$D/main.go", blocked: true},
		{name: "variable with an operator", command: "for i in 1; do echo x > /tmp/${i:+..}/main.go; done", blocked: true},
		{name: "substituted part", command: "echo x > /tmp/$(echo ..)/main.go", blocked: true},
		{name: "backticks part", command: "echo x > /tmp/`echo ..`/main.go", blocked: true},
		{name: "basename as a part", command: "f=..; echo x > /tmp/$(basename $f)/main.go", blocked: true},
		{name: "basename after a dot", command: "echo x > /tmp/.$(basename $f)/main.go", blocked: true},
		{name: "basename then another command", command: "echo x > /tmp/$(basename a\necho ../b).go", blocked: true},
		{name: "date with dots", command: "echo x > /tmp/$(date +..)/main.go", blocked: true},
		{name: "braces build a parent", command: "echo x | tee /tmp/.{.,x}/main.go", blocked: true},
		{name: "pattern matches a parent", command: "echo x > /tmp/.?/main.go", blocked: true},
		{name: "random number set", command: "RANDOM=..; echo x > /tmp/$RANDOM/main.go", blocked: true},
		{name: "variable named like a command", command: "update=..; echo x > /tmp/$update/main.go", blocked: true},
		{name: "escaped quote that opens", command: `sh -c "echo x > /tmp/a\"b c/../../main.go\""`, blocked: true},
		{name: "digit then an escaped quote that opens", command: `sh -c "echo x >&1\" /../main.go\""`, blocked: true},
		{name: "digit, an escape and a variable", command: `sh -c 'echo x >&1\n$H'`, blocked: true},
		{name: "digit, an escape and backticks", command: "sh -c 'echo x >&1\\n`cat h`'", blocked: true},
		{name: "tee to a date with blanks", command: `echo x | tee /tmp/log-$(date).txt`, blocked: true},
		{name: "tee to backticks with blanks", command: "echo x | tee /tmp/a`echo x main.go`", blocked: true},
		{name: "empty date after dots", command: `echo x > /tmp/..$(date +)/P/main.go`, blocked: true},
		{name: "process number after dots", command: `echo x > /tmp/..$$/P/main.go`, blocked: true},
		{name: "unset number after dots", command: `echo x > "/tmp/..$RANDOM/P/main.go"`, blocked: true},
		{name: "variable with a default", command: `: ${i:=../P}; echo x > /tmp/$i/main.go`, blocked: true},
		{name: "function argument", command: `f() { echo x > /tmp/$1/main.go; }; f ../P`, blocked: true},
		{name: "function named date", command: `date() { echo ../P; }; echo x > /tmp/$(date)/main.go`, blocked: true},
		{name: "parent from a quoted value", command: `D='.''.'; echo x > /tmp/$D/main.go`, blocked: true},
		{name: "dots joined by variables", command: `D=.; echo x > /tmp/$D$D/main.go`, blocked: true},
		{name: "dots joined by a substitution", command: `echo x > /tmp/.$(echo .)/main.go`, blocked: true},
		{name: "loop ends in a parent", command: `for i in a ..; do echo x > /tmp/$i/P/main.go; done`, blocked: true},
		{name: "escaped blank in quotes", command: `sh -c "echo x > /tmp/a\ b/../../main.go"`, blocked: true},
		{name: "inner quote that opens", command: `sh -c "echo x > /tmp/a' b/../../main.go'"`, blocked: true},
		{name: "pattern in the name", command: `echo x > /tmp/*/main.go`, blocked: true},
		{name: "bracket in the name", command: `echo x > /tmp/.[.]/main.go`, blocked: true},
		{name: "escaped quote, single quotes", command: `sh -c 'echo x > \"/tmp/a'`, blocked: true},
		{name: "escaped quotes in the name", command: `echo x > \"/tmp/victim\"`, blocked: true},
		{name: "digit, an escape and a path", command: `sh -c 'echo x >&1\n/main.go'`, blocked: true},
		{name: "quoted name in a quoted substitution", command: `X="$(echo x > "/tmp/a&b/../../main.go")"`, blocked: true},
		{name: "tee to a quoted name in a quoted substitution", command: `X="$(echo x | tee "/tmp/a;b" main.go)"`, blocked: true},
		{name: "dots after a variable", command: `echo x > /tmp/$D../main.go`, blocked: true},
		{name: "tee to a date after a quoted part", command: `echo x | tee "/tmp/log-"$(date).txt`, blocked: true},
		{name: "tee to a date format with blanks", command: `echo x | tee /tmp/log-$(date +%c).txt`, blocked: true},
		{name: "tee to a date format with a newline", command: `echo x | tee /tmp/$(date +%H%nmain.go)`, blocked: true},
		{name: "tee to printed text", command: `echo x | tee /tmp/$(echo a main.go)`, blocked: true},
		{name: "pattern in a default", command: `echo x | tee /tmp/${x:-.?}/main.go`, blocked: true},
		{name: "dot before a variable", command: `echo x > /tmp/.$D/main.go`, blocked: true},
		{name: "directory entered, then a parent", command: `cd ../x; D=..; echo x > /tmp/$D/main.go`, blocked: true},
		{name: "pattern beside a sum", command: "./x | tee /tmp/r$((i*10))*", blocked: true},
		{name: "tee past a product", command: "./x | tee /tmp/r$((i*10)).log main.go", blocked: true},
		{name: "tee past a sum", command: `./x | tee /tmp/run$((i+1)).log main.go`, blocked: true},
		{name: "tee past nested substitutions", command: `echo x | tee /tmp/$(basename $(pwd)).log main.go`, blocked: true},
		{name: "tee to text in a substitution", command: `echo x | tee /tmp/$(echo $(echo a main.go))`, blocked: true},
		{name: "redirect in nested substitutions", command: `x=$(basename $(echo x > main.go))`, blocked: true},
		{name: "loop over paths", command: "for d in .. a; do echo x > /tmp/$d/main.go; done", blocked: true},
		{name: "loop variable set again", command: "for i in 1 2; do i=..; echo x > /tmp/$i/main.go; done", blocked: true},
		{name: "loop variable read again", command: "for i in 1; do read i <<< ..; echo x > /tmp/$i/main.go; done", blocked: true},
		{name: "tee after nested quotes", command: `echo x | tee "/tmp/$(basename "$f").log" main.go`, blocked: true},
		{name: "both streams to a digit name with a suffix", command: "echo x >&1.log", blocked: true},
		{name: "quoted name", command: `echo x > "main file.go"`, blocked: true},
		{name: "second command joined", command: "echo x >/tmp/a;ls>main.go", blocked: true},

		// --- Descriptors and scratch files stay allowed ---
		{name: "stdout to stderr", command: "echo x >&2", blocked: false},
		{name: "duplicate with a blank", command: "echo x >& 2", blocked: false},
		{name: "duplicate then command", command: "echo x >&2; echo y 2>&1|cat", blocked: false},
		{name: "duplicate in backticks", command: "x=`cmd 2>&1`", blocked: false},
		{name: "duplicate in quotes", command: `sh -c "cmd 2>&1"`, blocked: false},
		{name: "close", command: "cmd 2>&-", blocked: false},
		{name: "move", command: "cmd 3>&2-", blocked: false},
		{name: "tee several scratch files", command: "cmd | tee -a /tmp/a /tmp/b 2>&1", blocked: false},
		{name: "tee to a descriptor's file", command: "cmd | tee /tmp/a 2>/dev/null", blocked: false},
		{name: "tmp in nested quotes", command: `sh -c "cmd > '/tmp/a'"`, blocked: false},
		{name: "both streams to devnull", command: "make >& /dev/null", blocked: false},
		{name: "both streams to devnull, joined", command: "make >&/dev/null", blocked: false},
		{name: "both streams to tmp", command: "go test ./... >& /tmp/out.log", blocked: false},
		{name: "quoted substitution", command: `cmd > "/tmp/out-$(date +%s).log" 2>&1`, blocked: false},
		{name: "quoted substitution, nested", command: `gofmt -d "$f" > "/tmp/$(basename "$f").diff"`, blocked: false},
		{name: "tee quoted substitution", command: `cmd | tee "/tmp/out-$(date +%s).log"`, blocked: false},
		{name: "tee substitution", command: "cmd | tee /tmp/out-$(date +%s).log", blocked: false},
		{name: "tee backticks", command: "cmd | tee /tmp/out-`date +%s`.log", blocked: false},
		{name: "quoted blank", command: `cmd > "/tmp/my file.log"`, blocked: false},
		{name: "tee quoted blank", command: `cmd | tee -a "/tmp/my file.log"`, blocked: false},
		{name: "tee then a comment", command: "go test 2>&1 | tee /tmp/t.log # keep the output", blocked: false},
		{name: "tee with an indented heredoc", command: "tee /tmp/a <<- EOF\n\tx\n\tEOF", blocked: false},
		{name: "tee with a quoted input", command: `tee /tmp/a <<< "hello world"`, blocked: false},
		{name: "duplicate in nested quotes", command: `bash -c "sh -c \"make 2>&1\""`, blocked: false},
		{name: "tee nested quotes with a blank", command: `cmd | tee "/tmp/$(basename "$f" .go).log"`, blocked: false},
		{name: "tee with escaped quotes as input", command: `tee /tmp/a <<< "a \"b\" c"`, blocked: false},
		{name: "duplicate before an escape", command: `printf 'make 2>&1\n' > /tmp/x.sh`, blocked: false},
		{name: "loop over numbers", command: "for i in 1 2 3; do go test ./... > /tmp/run$i.log 2>&1; done", blocked: false},
		{name: "loop over a range", command: `for i in {1..5}; do go test | tee "/tmp/run-${i}.log"; done`, blocked: false},
		{name: "loop over seq", command: "for i in $(seq 1 5); do make > /tmp/$i/out; done", blocked: false},
		{name: "loops over names", command: "for a in x 'y'; do\nfor b in p-1 \"q.r\"; do make > /tmp/$a.$b; done; done", blocked: false},
		{name: "process number", command: "make > /tmp/out.$$ 2>&1", blocked: false},
		{name: "random number", command: "make | tee /tmp/out-$RANDOM.log", blocked: false},
		{name: "escaped quotes in quotes", command: `sh -c "make > \"/tmp/x\""`, blocked: false},
		{name: "escaped quotes that close", command: `sh -c "echo \"a > /tmp/x\""`, blocked: false},
		{name: "letter before a number sign", command: "echo é# x; make > /tmp/é.log", blocked: false},
		{name: "duplicate before an escape in backticks", command: "x=`printf 'a 2>&1\\n'`", blocked: false},
		{name: "loop that prints its name", command: `for pkg in acp llm; do echo "pkg $pkg"; go test ./kit/$pkg 2>&1 | tee /tmp/$pkg.log; done`, blocked: false},
		{name: "loop with a flag of its name", command: `for i in 1 2 3; do curl -i URL/$i > /tmp/r$i.txt; done`, blocked: false},
		{name: "counting loop", command: `i=0; while [ $i -lt 3 ]; do ./x > /tmp/r$i; i=$((i+1)); done`, blocked: false},
		{name: "variable name", command: `name=foo; go test ./... > /tmp/$name.log`, blocked: false},
		{name: "variables joined by a dot", command: `go test ./a/... > /tmp/$pkg.$run`, blocked: false},
		{name: "basename of files", command: `for f in *.go; do gofmt "$f" > /tmp/$(basename $f); done`, blocked: false},
		{name: "commit name", command: `git diff main..HEAD > /tmp/$(git rev-parse --short HEAD).diff`, blocked: false},
		{name: "nested substitutions", command: `make > "/tmp/$(basename $(pwd)).log"`, blocked: false},
		{name: "date with dots", command: `make > /tmp/$(date +%Y.%m.%d).log`, blocked: false},
		{name: "date before a parent elsewhere", command: `cd ../x && make > /tmp/out-$(date +%s).log 2>&1`, blocked: false},
		{name: "quotes beside a parent elsewhere", command: `cd ../x && sh -c "make > /tmp/out 2>&1" && bash -c 'make 2>&1'`, blocked: false},
		{name: "braces", command: `make | tee /tmp/{a,b}.log`, blocked: false},
		{name: "process number beside a parent elsewhere", command: "diff ../a b; make > /tmp/out.$$", blocked: false},
		{name: "loop beside a directory entered", command: `cd ../other && for i in 1 2 3; do go test ./... > /tmp/run$i.log 2>&1; done`, blocked: false},
		{name: "loop that goes back", command: `for d in kit cmd; do cd $d; go vet ./... > /tmp/vet-$d.txt 2>&1; cd ..; done`, blocked: false},
		{name: "loop over a command by its path", command: `for i in 1 2 3; do ../bin/x > /tmp/r$i; done`, blocked: false},
		{name: "loop beside another directory", command: `for i in 1 2; do make -C ../x > /tmp/r$i; done`, blocked: false},
		{name: "tee to a basename", command: `./x | tee /tmp/$(basename $f).log`, blocked: false},
		{name: "tee to a commit name", command: `./x | tee /tmp/x-$(git rev-parse --short HEAD).log`, blocked: false},
		{name: "tee to a sum", command: `./x | tee /tmp/run$((i+1)).log`, blocked: false},
		{name: "tee to a quoted substitution between", command: `./x | tee /tmp/"$(basename "$f")".log`, blocked: false},
		{name: "variables joined beside a dot", command: `go test . > /tmp/$pkg.$run`, blocked: false},
		{name: "quoted brackets", command: `./x > "/tmp/out [1].txt"`, blocked: false},
		{name: "tee to nested substitutions", command: `./x | tee /tmp/$(basename $(pwd)).log`, blocked: false},
		{name: "redirect to a date with blanks", command: "make > /tmp/$(date).log", blocked: false},
		{name: "loop beside a directory pushed", command: "pushd ../x; for i in 1 2; do make > /tmp/r$i; done", blocked: false},
		{name: "dot as a part", command: "D=.; make > /tmp/$D/out.log", blocked: false},
		{name: "sum with a product", command: "for i in 1 2; do ./x > /tmp/r$((i*10)).log; done", blocked: false},
		{name: "tee to a sum with a product", command: "./x | tee /tmp/r$(($i * 10)).log", blocked: false},
		{name: "variable cut short", command: `./x > /tmp/${f##*/}.log`, blocked: false},
		{name: "array element", command: `./x | tee /tmp/${arr[0]}.log`, blocked: false},
		{name: "quoted substitution with a pipe", command: `./x > "/tmp/$(echo "$f" | tr / _).log"`, blocked: false},
		{name: "quoted nested substitutions", command: `./x > "/tmp/$(basename "$(pwd)").log"`, blocked: false},
		{name: "loop beside a script's parent", command: `cd "$(dirname "$0")/.." && for i in 1 2; do ./x > /tmp/r$i; done`, blocked: false},
		{name: "loop over a timed command", command: `for i in 1 2; do time ../bin/x > /tmp/r$i; done`, blocked: false},
		{name: "loop over a limited command", command: `for i in 1 2; do timeout 5 ../bin/x > /tmp/r$i; done`, blocked: false},
		{name: "tmp in backticks", command: "x=`make > /tmp/x`", blocked: false},
		{name: "tmp then a newline escape", command: `printf 'make > /tmp/x\n' > /tmp/x.sh`, blocked: false},
		{name: "duplicate after an apostrophe", command: "# don't stop\necho \"it's\"; sh -c 'make 2>&1'", blocked: false},
		{name: "duplicate before more lines", command: `printf 'make 2>&1\necho done\n' > /tmp/x.sh`, blocked: false},
		{name: "tee in an input's name", command: "tee /tmp/a < /tmp/tee.txt", blocked: false},
		{name: "duplicate ends a sentence", command: `echo "run make 2>&1." > /tmp/x`, blocked: false},
		{name: "duplicate in JSON", command: `echo '{"command":"ls 2>&1"}' | cat`, blocked: false},
		{name: "duplicate before a continued line", command: "make 2>&1\\\n | tail", blocked: false},
		{name: "duplicates in two backticks", command: "a=`x 2>&1` b=`y`", blocked: false},
		{name: "reference in a scratch file", command: "cat > /tmp/a.rs <<EOF\nfn f() -> &str\nEOF", blocked: false},
		{name: "two dots in a name", command: "git diff a..b > /tmp/a..b.diff", blocked: false},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			result := fileWriteGuard(tt.command)
			if tt.blocked && result == "" {
				t.Errorf("expected command to be blocked: %s", tt.command)
			}
			if !tt.blocked && result != "" {
				t.Errorf("expected command to be allowed, got: %s\ncommand: %s", result, tt.command)
			}
		})
	}
}

func TestFileWriteGuardErrorMessage(t *testing.T) {
	// Verify the error message includes the target for debuggability.
	result := fileWriteGuard("echo hello > output.txt")
	if result == "" {
		t.Fatal("expected non-empty error")
	}
	// Should mention the file and the alternative tools.
	for _, want := range []string{"output.txt", "edit_file", "write_file"} {
		if !strings.Contains(result, want) {
			t.Errorf("error message missing %q: %s", want, result)
		}
	}
}

// TestSearchCommandGuard checks search commands are refused, naming a replacement.
func TestSearchCommandGuard(t *testing.T) {
	tests := []struct {
		name    string
		command string
		blocked bool
	}{
		// Allowed — non-search bash commands stay allowed.
		{"build", "go build ./...", false},
		{"echo no search tool", "echo grep is a word", false},
		{"go test", "go test ./agent/...", false},
		{"make build", "make build", false},

		// Blocked — direct invocations.
		{"grep", "grep -r TODO .", true},
		{"rg", "rg pattern", true},
		{"ripgrep", "ripgrep pattern", true},
		{"ag", "ag pattern .", true},
		{"ack", "ack TODO", true},
		{"find", "find . -name '*.go'", true},

		// Blocked: chained after separators.
		{"chained with &&", "cd src && grep TODO .", true},
		{"chained with ;", "cd src; grep TODO .", true},
		{"piped from another command", "cat *.go | grep TODO", true},

		// Blocked: newline-separated multi-line commands.
		{"newline-separated", "cd src\ngrep TODO .", true},
		{"newline at start of second tool", "echo hi\nfind . -name '*.go'", true},
		{"newline + spaces before tool", "set -e\n  rg pattern", true},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			result := searchCommandGuard(tt.command)
			if tt.blocked && result == "" {
				t.Errorf("expected blocked: %s", tt.command)
			}
			if !tt.blocked && result != "" {
				t.Errorf("expected allowed but got: %s\ncommand: %s", result, tt.command)
			}
			if tt.blocked && !strings.Contains(result, "search_project") {
				t.Errorf("blocked-search error should name search_project: %s", result)
			}
		})
	}
}

// TestDestructiveCommandGuard checks which rm and git commands are blocked.
func TestDestructiveCommandGuard(t *testing.T) {
	tests := []struct {
		name    string
		command string
		blocked bool
	}{
		// Allowed.
		{"rm single file", "rm /tmp/scratch.log", false},
		{"rm with -f only", "rm -f /tmp/scratch.log", false},
		{"rm with --recursive alone (interactive)", "rm --recursive build/", false},
		{"git status", "git status", false},
		{"git diff", "git diff HEAD~1", false},
		{"git log", "git log --oneline -5", false},
		{"git fetch", "git fetch", false},

		// Blocked — recursive force delete in any flag order.
		{"rm -rf", "rm -rf build/", true},
		{"rm -fr", "rm -fr build/", true},
		{"rm with -rf among other flags", "rm -vrf build/", true},
		{"rm long flags", "rm --recursive --force build/", true},
		{"rm long flags reversed", "rm --force --recursive build/", true},

		// Blocked: recursive and force in separate short-flag tokens.
		{"rm split -r -f", "rm -r -f build/", true},
		{"rm split -f -r", "rm -f -r build/", true},
		{"rm split with extra flag between", "rm -r -v -f build/", true},
		{"rm split with prepended -v", "rm -v -r -f build/", true},
		// Allowed: a separator between the r and f flags.
		{"rm -r then separator then -f not cross-fired", "rm -r foo; cmd -f bar", false},

		// Blocked — git destructive ops.
		{"git push", "git push origin main", true},
		{"git push force", "git push --force origin main", true},
		{"git checkout file", "git checkout -- file.go", true},
		{"git checkout branch", "git checkout main", true},
		{"git switch", "git switch main", true},
		{"git reset hard", "git reset --hard HEAD~1", true},
		{"git clean -fd", "git clean -fd", true},
		{"git clean --force", "git clean --force", true},
		{"git clean --force -d", "git clean --force -d", true},
		{"git clean -f -d", "git clean -f -d", true},

		// Blocked: newline-separated destructive variants.
		{"rm long flags newline separated", "rm --recursive\n--force build/", true},
		{"rm split flags newline separated", "rm -r\n-f build/", true},
		{"git reset hard newline", "git reset\n--hard HEAD", true},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			result := destructiveCommandGuard(tt.command)
			if tt.blocked && result == "" {
				t.Errorf("expected blocked: %s", tt.command)
			}
			if !tt.blocked && result != "" {
				t.Errorf("expected allowed but got: %s\ncommand: %s", result, tt.command)
			}
		})
	}
}

// TestRedactCommandPreview checks masking and rune-safe truncation.
func TestRedactCommandPreview(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name        string
		in          string
		wantSuffix  string // expected suffix of the result; empty means no truncation
		wantPrefix  string // result must begin with this
		wantValid   bool   // result must be valid UTF-8
		shouldEqual string // when set, result must equal this exactly
	}{
		{
			name:        "short ASCII passes through trimmed",
			in:          "  go build ./...  ",
			shouldEqual: "go build ./...",
			wantValid:   true,
		},
		{
			name:       "long ASCII truncates with ellipsis",
			in:         strings.Repeat("a", 100),
			wantPrefix: strings.Repeat("a", 64),
			wantSuffix: "…",
			wantValid:  true,
		},
		{
			name: "multibyte glyph at cap boundary backs up to rune start",
			// Byte 64 lands inside a 3-byte CJK rune.
			in:         strings.Repeat("a", 63) + "世" + strings.Repeat("b", 30),
			wantPrefix: strings.Repeat("a", 63),
			wantSuffix: "…",
			wantValid:  true,
		},
		{
			name: "all multibyte content truncates cleanly",
			// The cut at 64 lands inside the 22nd rune.
			in:         strings.Repeat("世", 30),
			wantPrefix: strings.Repeat("世", 21), // 21 * 3 = 63 bytes <= 64
			wantSuffix: "…",
			wantValid:  true,
		},

		// Env-var masking: VALUE becomes <redacted>, the rest stays.
		{
			name:        "leading env assignment masked",
			in:          "OPENAI_API_KEY=sk-abc123 ./script.sh",
			shouldEqual: "OPENAI_API_KEY=<redacted> ./script.sh",
			wantValid:   true,
		},
		{
			name:        "multiple assignments all masked",
			in:          "FOO=bar BAZ=qux ./run",
			shouldEqual: "FOO=<redacted> BAZ=<redacted> ./run",
			wantValid:   true,
		},
		{
			name:        "non-secret env still over-redacted (acceptable)",
			in:          "PATH=/usr/bin echo hi",
			shouldEqual: "PATH=<redacted> echo hi",
			wantValid:   true,
		},
		{
			name:        "no equals sign — no masking",
			in:          "echo hello",
			shouldEqual: "echo hello",
			wantValid:   true,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			got := redactCommandPreview(tt.in)
			if tt.shouldEqual != "" && got != tt.shouldEqual {
				t.Errorf("got %q, want %q", got, tt.shouldEqual)
			}
			if tt.wantPrefix != "" && !strings.HasPrefix(got, tt.wantPrefix) {
				t.Errorf("got %q, want prefix %q", got, tt.wantPrefix)
			}
			if tt.wantSuffix != "" && !strings.HasSuffix(got, tt.wantSuffix) {
				t.Errorf("got %q, want suffix %q", got, tt.wantSuffix)
			}
			if tt.wantValid && !utf8.ValidString(got) {
				t.Errorf("got %q is not valid UTF-8", got)
			}
		})
	}
}

// TestGuardCommand checks each guard's class, message and precedence.
func TestGuardCommand(t *testing.T) {
	tests := []struct {
		name         string
		command      string
		blocked      bool
		wantClass    GuardClass
		wantContains string
	}{
		// Single-guard rows — each command triggers exactly one guard.
		{"allowed build", "go build ./...", false, GuardNone, ""},
		{"file write blocked", "echo x > out.txt", true, GuardFileWrite, "write_file"},
		{"search blocked", "grep TODO .", true, GuardSearch, "search_project"},
		{"destructive blocked", "rm -rf build/", true, GuardDestructive, "destructive"},

		// Overlap rows: search wins over the approval-eligible classes.
		{"search precedence over file-write", "grep TODO . > out.txt", true, GuardSearch, "search_project"},
		{"search precedence over destructive", "grep TODO . && rm -rf build/", true, GuardSearch, "search_project"},
		// fileWriteGuard runs before destructiveCommandGuard.
		{"file-write precedence over destructive", "echo x > out.txt && rm -rf build/", true, GuardFileWrite, "write_file"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			class, result := Classify(tt.command)
			if class != tt.wantClass {
				t.Errorf("Classify(%q) class = %v, want %v", tt.command, class, tt.wantClass)
			}
			if tt.blocked && result == "" {
				t.Errorf("expected blocked: %s", tt.command)
			}
			if !tt.blocked && result != "" {
				t.Errorf("expected allowed but got: %s\ncommand: %s", result, tt.command)
			}
			if tt.blocked && tt.wantContains != "" && !strings.Contains(result, tt.wantContains) {
				t.Errorf("expected error containing %q, got: %s", tt.wantContains, result)
			}
		})
	}
}
