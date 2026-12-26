package main

import (
	"bytes"
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"my-bookmark/internal/store"
)

type fakeAdminLinkDB struct {
	linkCalls   int
	unlinkCalls int
	listCalls   int
	lastBase    string
	lastAlias   string
	lastDryRun  bool
	linkRes     store.AccountLink
	unlinkRes   store.AccountLink
	listRes     []store.AccountLink
	err         error
}

func (f *fakeAdminLinkDB) AdminLink(ctx context.Context, base, alias string, dryRun bool) (store.AccountLink, error) {
	if err := ctx.Err(); err != nil {
		return store.AccountLink{}, err
	}
	f.linkCalls++
	f.lastBase, f.lastAlias, f.lastDryRun = base, alias, dryRun
	if f.err != nil {
		return store.AccountLink{}, f.err
	}
	return f.linkRes, nil
}

func (f *fakeAdminLinkDB) AdminUnlink(ctx context.Context, alias string, dryRun bool) (store.AccountLink, error) {
	if err := ctx.Err(); err != nil {
		return store.AccountLink{}, err
	}
	f.unlinkCalls++
	f.lastAlias, f.lastDryRun = alias, dryRun
	if f.err != nil {
		return store.AccountLink{}, f.err
	}
	return f.unlinkRes, nil
}

func (f *fakeAdminLinkDB) AdminListLinks(ctx context.Context, base string) ([]store.AccountLink, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	f.listCalls++
	f.lastBase = base
	if f.err != nil {
		return nil, f.err
	}
	return f.listRes, nil
}

// [R-01][R-02][R-03][I-02] link サブコマンドと --dry-run の正常系
func TestLinkCommand_R01_R02_R03_I02(t *testing.T) {
	db := &fakeAdminLinkDB{
		linkRes: store.AccountLink{
			LoginID:   store.Hash("alias"),
			BaseID:    store.Hash("base"),
			Email:     "alias@example.jp",
			CreatedAt: time.Date(2026, 12, 26, 8, 0, 0, 0, time.UTC),
		},
	}
	var out, errBuf bytes.Buffer
	err := run(context.Background(), []string{
		"--project", "test-proj",
		"link",
		"--base", "base@example.com",
		"--alias", "alias@example.jp",
		"--dry-run",
	}, func(context.Context, string) (adminLinkStore, func(), error) {
		return db, func() {}, nil
	}, &out, &errBuf)
	if err != nil {
		t.Fatalf("unexpected err: %v (stderr=%s)", err, errBuf.String())
	}
	if db.linkCalls != 1 || db.lastBase != "base@example.com" || db.lastAlias != "alias@example.jp" || !db.lastDryRun {
		t.Fatalf("unexpected store call: %+v", db)
	}
	got := out.String()
	for _, want := range []string{"base_id=" + db.linkRes.BaseID, "login_id=" + db.linkRes.LoginID, "email=alias@example.jp", "dry-run=true"} {
		if !strings.Contains(got, want) {
			t.Fatalf("stdout missing %q: %s", want, got)
		}
	}
	if strings.Contains(got, "csrf") || strings.Contains(got, "session") {
		t.Fatalf("stdout leaked sensitive terms: %s", got)
	}
}

// [R-04][R-05] unlink と list（0件・複数件）の正常系
func TestUnlinkAndListCommands_R04_R05(t *testing.T) {
	baseID, aliasID := store.Hash("base"), store.Hash("alias")
	db := &fakeAdminLinkDB{
		unlinkRes: store.AccountLink{LoginID: aliasID, BaseID: baseID, Email: "alias@example.jp"},
	}
	var out, errBuf bytes.Buffer
	err := run(context.Background(), []string{"--project", "test-proj", "unlink", "--alias", "alias@example.jp"},
		func(context.Context, string) (adminLinkStore, func(), error) { return db, func() {}, nil }, &out, &errBuf)
	if err != nil || db.unlinkCalls != 1 || db.lastDryRun {
		t.Fatalf("unlink: err=%v calls=%d dry=%v", err, db.unlinkCalls, db.lastDryRun)
	}
	if !strings.Contains(out.String(), "login_id="+aliasID) || !strings.Contains(out.String(), "base_id="+baseID) {
		t.Fatalf("unlink output: %s", out.String())
	}

	// list 0件
	out.Reset()
	db.listRes = nil
	if err := run(context.Background(), []string{"--project", "test-proj", "list"},
		func(context.Context, string) (adminLinkStore, func(), error) { return db, func() {}, nil }, &out, &errBuf); err != nil {
		t.Fatalf("empty list err: %v", err)
	}
	if !strings.Contains(out.String(), "名寄せはありません") {
		t.Fatalf("expected empty message, got: %s", out.String())
	}

	// list 2件（確定済み + 事前登録）
	out.Reset()
	db.listRes = []store.AccountLink{
		{LoginID: aliasID, BaseID: baseID, Email: "a@example.jp", CreatedAt: time.Date(2026, 12, 26, 1, 0, 0, 0, time.UTC)},
		{LoginID: "", BaseID: baseID, Email: "b@example.jp", CreatedAt: time.Date(2026, 12, 26, 2, 0, 0, 0, time.UTC)},
	}
	if err := run(context.Background(), []string{"--project", "test-proj", "list", "--base", "base@example.com"},
		func(context.Context, string) (adminLinkStore, func(), error) { return db, func() {}, nil }, &out, &errBuf); err != nil {
		t.Fatalf("list err: %v", err)
	}
	lines := strings.Split(strings.TrimSpace(out.String()), "\n")
	if len(lines) != 2 || !strings.Contains(lines[0], "a@example.jp") || !strings.Contains(lines[0], "status=linked") ||
		!strings.Contains(lines[1], "b@example.jp") || !strings.Contains(lines[1], "login_id=(pending)") || !strings.Contains(lines[1], "status=pending") {
		t.Fatalf("unexpected list output: %s", out.String())
	}
}

// [I-01][E-01][E-02][E-03][E-04] 引数エラー・ストアエラー・コンテキストキャンセル
func TestLinkAccountsErrors_I01_E01_E02_E03_E04(t *testing.T) {
	openCalled := false
	failOpen := func(context.Context, string) (adminLinkStore, func(), error) {
		openCalled = true
		return &fakeAdminLinkDB{}, func() {}, nil
	}

	for _, tc := range []struct {
		name string
		args []string
	}{
		{name: "missing project", args: []string{"list"}},
		{name: "missing command", args: []string{"--project", "p"}},
		{name: "unknown command", args: []string{"--project", "p", "bogus"}},
		{name: "link missing base", args: []string{"--project", "p", "link", "--alias", "b@y.jp"}},
		{name: "link missing alias", args: []string{"--project", "p", "link", "--base", "a@x.com"}},
		{name: "link same email", args: []string{"--project", "p", "link", "--base", "a@x.com", "--alias", "A@X.COM"}},
		{name: "link invalid email", args: []string{"--project", "p", "link", "--base", "bad", "--alias", "b@y.jp"}},
		{name: "unlink missing alias", args: []string{"--project", "p", "unlink"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			openCalled = false
			var out, errBuf bytes.Buffer
			if err := run(context.Background(), tc.args, failOpen, &out, &errBuf); err == nil {
				t.Fatalf("expected error for args %v", tc.args)
			}
			if openCalled {
				t.Fatalf("store should not be opened for invalid args %v", tc.args)
			}
		})
	}

	// [E-03] ストアエラーの日本語メッセージ変換
	for _, tc := range []struct {
		err  error
		want string
	}{
		{store.ErrLinkLimit, "上限"},
		{store.ErrLinkRejected, "名寄せできません"},
		{store.ErrNotFound, "見つかりません"},
		{store.ErrInvalidLinkInput, "入力"},
	} {
		t.Run(tc.err.Error(), func(t *testing.T) {
			db := &fakeAdminLinkDB{err: tc.err}
			var out, errBuf bytes.Buffer
			err := run(context.Background(), []string{"--project", "p", "link", "--base", "a@x.com", "--alias", "b@y.jp"},
				func(context.Context, string) (adminLinkStore, func(), error) { return db, func() {}, nil }, &out, &errBuf)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("got err=%v, want containing %q", err, tc.want)
			}
		})
	}

	// [E-04] キャンセル済みコンテキスト
	cancelled, cancel := context.WithCancel(context.Background())
	cancel()
	var out, errBuf bytes.Buffer
	db := &fakeAdminLinkDB{}
	if err := run(cancelled, []string{"--project", "p", "list"},
		func(context.Context, string) (adminLinkStore, func(), error) { return db, func() {}, nil }, &out, &errBuf); !errors.Is(err, context.Canceled) {
		t.Fatalf("got err=%v, want context.Canceled", err)
	}
}
