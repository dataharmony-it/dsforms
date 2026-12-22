package store

import (
	"reflect"
	"testing"
)

func TestSettingsRoundTrip(t *testing.T) {
	t.Parallel()
	s := mustNew(t)

	if _, found, err := s.GetSetting("missing"); err != nil || found {
		t.Fatalf("absent setting: found=%t err=%v", found, err)
	}
	if err := s.SetSetting("k", "v"); err != nil {
		t.Fatal(err)
	}
	v, found, err := s.GetSetting("k")
	if err != nil || !found || v != "v" {
		t.Fatalf("got (%q,%t,%v)", v, found, err)
	}
	if err := s.SetSetting("k", "v2"); err != nil {
		t.Fatal(err)
	}
	v, found, _ = s.GetSetting("k")
	if !found || v != "v2" {
		t.Fatalf("upsert got (%q,%t)", v, found)
	}
	// An empty value is a real override, not an absent row.
	if err := s.SetSetting("k", ""); err != nil {
		t.Fatal(err)
	}
	v, found, _ = s.GetSetting("k")
	if !found || v != "" {
		t.Fatalf("empty override got (%q,%t)", v, found)
	}
	all, err := s.GetSettings()
	if err != nil || all["k"] != "" {
		t.Fatalf("GetSettings = %v, %v", all, err)
	}
	if err := s.DeleteSetting("k"); err != nil {
		t.Fatal(err)
	}
	if _, found, _ := s.GetSetting("k"); found {
		t.Error("DeleteSetting left the row")
	}
}

func TestNotifyEmailsRoundTripAndCascade(t *testing.T) {
	t.Parallel()
	s := mustNew(t)
	f := Form{ID: "f1", Name: "Contact", EmailTo: "primary@example.com"}
	if err := s.CreateForm(f); err != nil {
		t.Fatal(err)
	}
	if err := s.SetNotifyEmails("f1", []string{"a@example.com", "b@example.com"}); err != nil {
		t.Fatal(err)
	}
	got, err := s.ListNotifyEmails("f1")
	if err != nil || !reflect.DeepEqual(got, []string{"a@example.com", "b@example.com"}) {
		t.Fatalf("ListNotifyEmails = %v, %v", got, err)
	}
	if err := s.SetNotifyEmails("f1", []string{"c@example.com"}); err != nil {
		t.Fatal(err)
	}
	got, _ = s.ListNotifyEmails("f1")
	if !reflect.DeepEqual(got, []string{"c@example.com"}) {
		t.Fatalf("replace = %v", got)
	}
	if err := s.DeleteForm("f1"); err != nil {
		t.Fatal(err)
	}
	got, err = s.ListNotifyEmails("f1")
	if err != nil || len(got) != 0 {
		t.Fatalf("cascade failed: %v, %v", got, err)
	}
}

func TestFormSettingColumnsRoundTrip(t *testing.T) {
	t.Parallel()
	s := mustNew(t)
	f := Form{
		ID: "f1", Name: "Contact", EmailTo: "me@example.com", SpamThreshold: -1,
		SpamIgnoredFields:  []string{"cf-turnstile-response"},
		NotificationHeader: "Hello", NotificationMessage: "Review", NotificationIgnoredFields: []string{"email"},
	}
	if err := s.CreateForm(f); err != nil {
		t.Fatal(err)
	}
	got, err := s.GetForm("f1")
	if err != nil {
		t.Fatal(err)
	}
	if got.SpamThreshold != -1 || !reflect.DeepEqual(got.SpamIgnoredFields, f.SpamIgnoredFields) ||
		got.NotificationHeader != "Hello" || got.NotificationMessage != "Review" ||
		!reflect.DeepEqual(got.NotificationIgnoredFields, f.NotificationIgnoredFields) {
		t.Fatalf("GetForm = %+v", got)
	}
	got.NotificationIgnoredFields = []string{"name"}
	if err := s.UpdateForm(got); err != nil {
		t.Fatal(err)
	}
	got, _ = s.GetForm("f1")
	if !reflect.DeepEqual(got.NotificationIgnoredFields, []string{"name"}) {
		t.Fatalf("UpdateForm lost notification ignored fields: %+v", got)
	}
}

func TestFormFieldKeys(t *testing.T) {
	t.Parallel()
	s := mustNew(t)
	if err := s.CreateForm(Form{ID: "f1", Name: "Contact"}); err != nil {
		t.Fatal(err)
	}
	for _, data := range []string{
		`{"email":"a@example.com","message":"hi"}`,
		`{"email":"b@example.com","cf-turnstile-response":"token"}`,
		`not json`,
	} {
		if err := s.CreateSubmission(Submission{ID: "s-" + data, FormID: "f1", RawData: data}); err != nil {
			t.Fatal(err)
		}
	}
	if err := s.CreateForm(Form{ID: "f2", Name: "Other"}); err != nil {
		t.Fatal(err)
	}
	if err := s.CreateSubmission(Submission{ID: "other", FormID: "f2", RawData: `{"secret":"x"}`}); err != nil {
		t.Fatal(err)
	}
	got, err := s.FormFieldKeys("f1")
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"cf-turnstile-response", "email", "message"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("FormFieldKeys = %v, want %v", got, want)
	}
}
