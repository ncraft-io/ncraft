package fileaccess

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"strings"
	"testing"
)

func TestReadRequiresExactDecision(t *testing.T) {
	body := "approved"
	d := Decision{Contract: Contract, Target: Target{"A7", 1, Preview}, Object: Object{fmt.Sprintf("%x", sha256.Sum256([]byte(body))), int64(len(body)), "text/plain"}, Revision: "1"}
	for _, tc := range []struct {
		name    string
		change  func(*Decision)
		when    int
		content string
		ok      bool
	}{
		{"same", nil, 0, body, true},
		{"withdraw-before-open", func(d *Decision) { d.Revision = "2" }, 1, body, false},
		{"withdraw-before-send", func(d *Decision) { d.Revision = "2" }, 2, body, false},
		{"substitute", func(d *Decision) { d.Target.Purpose = Download }, 2, body, false},
		{"stale", func(d *Decision) { d.Target.Version++ }, 2, body, false},
		{"short", nil, 0, "app", false}, {"long", nil, 0, "approved!", false}, {"corrupt", nil, 0, "APPROVED", false},
		{"offline", nil, 2, body, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			checked, opened := 0, false
			data, err := Read(t.Context(), d, func(_ context.Context, phase Phase) (Decision, error) {
				if phase != Phase(checked) {
					t.Fatal("incorrect phase")
				}
				checked++
				cur := d
				if checked == tc.when {
					if tc.change == nil {
						return Decision{}, errors.New("offline")
					}
					tc.change(&cur)
				}
				return cur, nil
			}, func(_ context.Context, o Object) (io.ReadCloser, error) {
				if o != d.Object {
					t.Fatal("wrong object")
				}
				opened = true
				return io.NopCloser(strings.NewReader(tc.content)), nil
			})
			if (err == nil) != tc.ok || tc.ok && (string(data) != body || checked != 2) || !tc.ok && data != nil || tc.when == 1 && opened {
				t.Fatal(err, checked, opened)
			}
		})
	}
	for _, change := range []func(*Decision){
		func(d *Decision) { d.Contract = "file.records.v2" }, func(d *Decision) { d.Object.Size = MaxBytes + 1 },
		func(d *Decision) { d.Target.RecordID = "../A7" }, func(d *Decision) { d.Target.Purpose = "write" }, func(d *Decision) { d.Revision = "" },
	} {
		bad := d
		change(&bad)
		if _, err := Read(t.Context(), bad, func(context.Context, Phase) (Decision, error) { t.Fatal("invalid decision evaluated"); return bad, nil }, func(context.Context, Object) (io.ReadCloser, error) { t.Fatal("opened"); return nil, nil }); err == nil {
			t.Fatal("unsupported restriction")
		}
	}
}

func TestCapabilities(t *testing.T) {
	if !Supports(Preview, "", []string{"fields", "preview", "rows"}) || !Supports(Download, "", []string{"download", "fields", "rows"}) {
		t.Fatal("compiled capabilities")
	}
	for _, list := range [][]string{{"fields", "preview", "rows", "other"}, {"download", "fields", "rows"}, {"rows", "fields"}, {"fields", "preview", "rows", "rows"}} {
		if Supports(Preview, "", list) {
			t.Fatal("unreviewed capability set")
		}
	}
}
