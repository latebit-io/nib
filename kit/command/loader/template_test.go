package loader

import "testing"

func TestSubstitute_ArgumentsRaw(t *testing.T) {
	// $ARGUMENTS is the verbatim string, internal whitespace kept.
	got := Substitute("review this: $ARGUMENTS", "  hello  world  ")
	want := "review this:   hello  world  "
	if got != want {
		t.Errorf("got %q, want %q", got, want)
	}
}

func TestSubstitute_AtSignNormalizes(t *testing.T) {
	// $@ joins tokens with single spaces, outer whitespace stripped.
	got := Substitute("focus: $@", "  hello  world  ")
	want := "focus: hello world"
	if got != want {
		t.Errorf("got %q, want %q", got, want)
	}
}

func TestSubstitute_PositionalArgs(t *testing.T) {
	got := Substitute("$1 wrote $2 lines about $3", "fritz 47 slash-commands")
	want := "fritz wrote 47 lines about slash-commands"
	if got != want {
		t.Errorf("got %q, want %q", got, want)
	}
}

func TestSubstitute_PositionalBeyondRangeIsEmpty(t *testing.T) {
	// A missing positional argument renders as an empty string.
	got := Substitute("a=$1 b=$2 c=$3", "one two")
	want := "a=one b=two c="
	if got != want {
		t.Errorf("got %q, want %q", got, want)
	}
}

func TestSubstitute_MultiDigitPositional(t *testing.T) {
	args := "a b c d e f g h i j k"
	got := Substitute("tenth=$10 eleventh=$11", args)
	want := "tenth=j eleventh=k"
	if got != want {
		t.Errorf("got %q, want %q", got, want)
	}
}

func TestSubstitute_NoSubstitutionsLeftUntouched(t *testing.T) {
	// A template with no $-tokens passes through verbatim.
	got := Substitute("plain text  with   spaces", "ignored")
	want := "plain text  with   spaces"
	if got != want {
		t.Errorf("got %q, want %q", got, want)
	}
}

func TestSubstitute_EmptyArgs(t *testing.T) {
	// Empty args: $ARGUMENTS, $@ and $N all render empty.
	got := Substitute("[$1][$@][$ARGUMENTS]", "")
	want := "[][][]"
	if got != want {
		t.Errorf("got %q, want %q", got, want)
	}
}

func TestSubstitute_NonDigitDollarsPassThrough(t *testing.T) {
	// Any `$` except `$N`, `$@` and `$ARGUMENTS` is literal.
	got := Substitute("env=$HOME path=$XDG_CONFIG_HOME literal=$_", "ignored")
	want := "env=$HOME path=$XDG_CONFIG_HOME literal=$_"
	if got != want {
		t.Errorf("got %q, want %q", got, want)
	}
}

func TestSubstitute_DigitDollarIsAlwaysPositional(t *testing.T) {
	// With under five args, "$5.99" renders as ".99".
	got := Substitute("price is $5.99", "a b")
	want := "price is .99"
	if got != want {
		t.Errorf("got %q, want %q", got, want)
	}
}

func TestSubstitute_ArgumentsBoundary(t *testing.T) {
	// $ARGUMENTSish is not expanded as $ARGUMENTS.
	got := Substitute("$ARGUMENTSish vs $ARGUMENTS done", "hi")
	want := "$ARGUMENTSish vs hi done"
	if got != want {
		t.Errorf("got %q, want %q", got, want)
	}
}

func TestSubstitute_NoRecursiveExpansion(t *testing.T) {
	// A positional value containing "$ARGUMENTS" is not expanded again.
	got := Substitute("first=$1 then=$2", "$ARGUMENTS something")
	want := "first=$ARGUMENTS then=something"
	if got != want {
		t.Errorf("got %q, want %q", got, want)
	}
}
