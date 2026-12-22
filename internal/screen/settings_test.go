package screen

import "testing"

func TestDisabledSkipsScoringButNotBlockRules(t *testing.T) {
	t.Parallel()
	spammy := map[string]string{"message": "[url=http://spam.example]"}

	base := Input{FormID: "f", Fields: spammy, IP: "1.2.3.4", Threshold: DefaultThreshold}
	if !New(8).Decide(base).Hold {
		t.Fatal("fixture does not hold with scoring enabled")
	}

	disabled := base
	disabled.Disabled = true
	v := New(8).Decide(disabled)
	if v.Hold || v.Score != 0 {
		t.Errorf("disabled form held a spammy submission: %+v", v)
	}
	if v.Threshold != DefaultThreshold {
		t.Errorf("disabled verdict threshold = %d, want %d", v.Threshold, DefaultThreshold)
	}

	// A block rule still holds even when content scoring is off.
	withBlock := disabled
	withBlock.Rules = []Rule{{ID: "r1", Kind: KindBlock, Type: TypeIP, Value: "1.2.3.4"}}
	if !New(8).Decide(withBlock).Hold {
		t.Error("disabled form suppressed an explicit block rule")
	}

	// An allow rule still wins.
	withAllow := disabled
	withAllow.Rules = []Rule{{ID: "r2", Kind: KindAllow, Type: TypeIP, Value: "1.2.3.4"}}
	v = New(8).Decide(withAllow)
	if v.Hold || !v.Matched {
		t.Errorf("allow rule did not win: %+v", v)
	}
}

func TestIgnoredFieldsExcludedFromScoringOnly(t *testing.T) {
	t.Parallel()
	fields := map[string]string{
		"message":               "hello",
		"cf-turnstile-response": "[url=http://spam.example]",
		"CF-TURNSTILE-RESPONSE": "[url=http://spam.example]",
	}
	base := Input{FormID: "f", Fields: fields, IP: "1.2.3.4", Threshold: DefaultThreshold}
	before := New(8).Decide(base)
	if !before.Hold {
		t.Fatal("fixture does not hold without ignores")
	}

	ignored := base
	ignored.IgnoredFields = NormalizeIgnoredFields([]string{"cf-turnstile-response"})
	after := New(8).Decide(ignored)
	if after.Score != 6 {
		t.Errorf("score = %d, want 6 (only the case-variant sibling should score)", after.Score)
	}
	for _, sig := range after.Signals {
		if sig.Field == "cf-turnstile-response" {
			t.Errorf("ignored field produced a signal: %+v", sig)
		}
	}
	// The byte-different sibling is still scored: case folding here would be a
	// fail-open bypass, since HTTP field names are case-sensitive.
	var caseVariant bool
	for _, sig := range after.Signals {
		if sig.Field == "CF-TURNSTILE-RESPONSE" {
			caseVariant = true
		}
	}
	if !caseVariant {
		t.Error("case-variant sibling was also ignored")
	}

	// The caller's map is untouched: storage and operator rules still see it.
	if fields["cf-turnstile-response"] != "[url=http://spam.example]" {
		t.Error("Decide mutated the caller's field map")
	}
}

func TestNormalizeIgnoredFields(t *testing.T) {
	t.Parallel()
	// Field names are case-sensitive, so "b" and "B" are two fields, not a
	// duplicate — folding them would be a fail-open bypass.
	got := NormalizeIgnoredFields([]string{" b ", "B", "a", "", "a"})
	want := IgnoredFields{"B", "a", "b"}
	if len(got) != len(want) {
		t.Fatalf("got %v, want %v", got, want)
	}
	for i := range got {
		if got[i] != want[i] {
			t.Errorf("got %v, want %v", got, want)
		}
	}
}
