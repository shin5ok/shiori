package store

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"
)

func testHexID(seed string) string { return Hash(seed) }

// [R-01][E-01] メールアドレスと64桁IDの検証・正規化の単体テスト
func TestAdminLinkIdentifierValidation_R01_E01(t *testing.T) {
	validID := testHexID("user-1")
	cases := []struct {
		name      string
		input     string
		wantID    string
		wantEmail string
		wantErr   bool
	}{
		{name: "lowercase email", input: "user@example.com", wantEmail: "user@example.com"},
		{name: "uppercase and trimmed email", input: "  User@Example.JP  ", wantEmail: "user@example.jp"},
		{name: "64 hex login id", input: validID, wantID: validID},
		{name: "64 hex id trimmed", input: " " + validID + " ", wantID: validID},
		{name: "empty", input: "", wantErr: true},
		{name: "whitespace only", input: "   ", wantErr: true},
		{name: "invalid format", input: "not-an-email", wantErr: true},
		{name: "uppercase hex rejected as invalid email and id", input: strings.ToUpper(validID), wantErr: true},
		{name: "short hex rejected", input: validID[:32], wantErr: true},
		{name: "crlf injection rejected", input: "a@b.jp\r\nBcc: x@y.jp", wantErr: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			gotID, gotEmail, err := parseAccountIdentifier(tc.input)
			if tc.wantErr {
				if err == nil {
					t.Fatalf("expected error for %q, got id=%q email=%q", tc.input, gotID, gotEmail)
				}
				return
			}
			if err != nil {
				t.Fatalf("unexpected error for %q: %v", tc.input, err)
			}
			if gotID != tc.wantID || gotEmail != tc.wantEmail {
				t.Fatalf("got (%q, %q), want (%q, %q)", gotID, gotEmail, tc.wantID, tc.wantEmail)
			}
		})
	}
}

// [E-01] base と alias の同一指定・不正指定は Firestore 接続前に拒否する
func TestAdminLinkRejectsInvalidPair_E01(t *testing.T) {
	s := &Store{}
	ctx := context.Background()
	id := testHexID("same-id")
	for _, tc := range []struct {
		name  string
		base  string
		alias string
	}{
		{name: "empty base", base: "", alias: "b@example.jp"},
		{name: "empty alias", base: "a@example.com", alias: ""},
		{name: "invalid base", base: "bad", alias: "b@example.jp"},
		{name: "invalid alias", base: "a@example.com", alias: "bad"},
		{name: "same email ignoring case", base: "Same@Example.com", alias: " same@example.com "},
		{name: "same login id", base: id, alias: id},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := s.AdminLink(ctx, tc.base, tc.alias, false); !errors.Is(err, ErrInvalidLinkInput) {
				t.Fatalf("got err=%v, want ErrInvalidLinkInput", err)
			}
		})
	}
	if _, err := s.AdminUnlink(ctx, "invalid", false); !errors.Is(err, ErrInvalidLinkInput) {
		t.Fatalf("AdminUnlink invalid: got %v, want ErrInvalidLinkInput", err)
	}
	if _, err := s.AdminListLinks(ctx, "invalid"); !errors.Is(err, ErrInvalidLinkInput) {
		t.Fatalf("AdminListLinks invalid: got %v, want ErrInvalidLinkInput", err)
	}
}

// [R-02][E-02][E-06] sessions / api_tokens からの loginID 解決（要 Firestore Emulator）
func TestAdminLinkResolveLoginID_R02_E02_E06(t *testing.T) {
	s := linkStore(t)
	ctx := context.Background()
	u := Hash(RandomToken())[:8]
	sessEmail := "sess-" + u + "@example.com"
	sessID := testHexID("sess-" + u)
	if err := s.PutSession(ctx, RandomToken(), Session{
		LoginID:   sessID,
		Email:     sessEmail,
		User:      User{ID: sessID, Name: "Sess"},
		CSRF:      RandomToken(),
		ExpiresAt: time.Now().Add(time.Hour),
	}); err != nil {
		t.Fatal(err)
	}
	gotID, gotEmail, err := s.ResolveLoginID(ctx, "  "+strings.ToUpper(sessEmail)+" ")
	if err != nil || gotID != sessID || gotEmail != sessEmail {
		t.Fatalf("session resolve: (%q, %q, %v), want (%q, %q, nil)", gotID, gotEmail, err, sessID, sessEmail)
	}

	// api_tokens のみ存在する場合のフォールバック解決
	tokEmail := "tok-" + u + "@example.jp"
	tokID := testHexID("tok-" + u)
	if err := s.PutAPIToken(ctx, APIToken{
		User:      User{ID: tokID, Name: "Tok"},
		Email:     tokEmail,
		Hash:      Hash(RandomToken()),
		ExpiresAt: time.Now().Add(time.Hour),
	}); err != nil {
		t.Fatal(err)
	}
	gotID, gotEmail, err = s.ResolveLoginID(ctx, tokEmail)
	if err != nil || gotID != tokID || gotEmail != tokEmail {
		t.Fatalf("token resolve: (%q, %q, %v), want (%q, %q, nil)", gotID, gotEmail, err, tokID, tokEmail)
	}

	// [E-02] 未ログイン・不在アカウントは ErrNotFound
	if _, _, err := s.ResolveLoginID(ctx, "missing-"+u+"@example.com"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("missing email: got %v, want ErrNotFound", err)
	}

	// [E-06] 同一メールに複数の異なる login_id が存在する場合は ErrLinkRejected
	dupEmail := "dup-" + u + "@example.com"
	for i := 0; i < 2; i++ {
		id := testHexID(fmt.Sprintf("dup-%s-%d", u, i))
		if err := s.PutSession(ctx, RandomToken(), Session{
			LoginID:   id,
			Email:     dupEmail,
			User:      User{ID: id, Name: "Dup"},
			CSRF:      RandomToken(),
			ExpiresAt: time.Now().Add(time.Hour),
		}); err != nil {
			t.Fatal(err)
		}
	}
	if _, _, err := s.ResolveLoginID(ctx, dupEmail); !errors.Is(err, ErrLinkRejected) {
		t.Fatalf("ambiguous email: got %v, want ErrLinkRejected", err)
	}
}

// [R-03][R-04][R-05][R-06][I-01][I-02][I-03][I-04][E-03][E-04][E-05] 登録・一覧・解除・不変条件
func TestAdminLinkLifecycleAndInvariants_R03_R04_R05_R06_I01_I02_I03_I04_E03_E04_E05(t *testing.T) {
	s := linkStore(t)
	ctx := context.Background()
	prefix := Hash(RandomToken())[:8]

	putUserSession := func(label string) (string, string) {
		t.Helper()
		id := testHexID(prefix + "-" + label)
		email := label + "-" + prefix + "@example.com"
		if err := s.PutSession(ctx, RandomToken(), Session{
			LoginID:   id,
			Email:     email,
			User:      User{ID: id, Name: label},
			CSRF:      RandomToken(),
			ExpiresAt: time.Now().Add(time.Hour),
		}); err != nil {
			t.Fatal(err)
		}
		return id, email
	}

	baseID, baseEmail := putUserSession("base")
	aliasID, aliasEmail := putUserSession("alias")

	// [R-06] 0件時は空スライス
	if empty, err := s.AdminListLinks(ctx, baseEmail); err != nil || len(empty) != 0 {
		t.Fatalf("empty list: %#v %v", empty, err)
	}

	// [R-03] dryRun=true は書き込まない
	preview, err := s.AdminLink(ctx, baseEmail, aliasEmail, true)
	if err != nil || preview.BaseID != baseID || preview.LoginID != aliasID || preview.Email != aliasEmail {
		t.Fatalf("dry-run link: %#v %v", preview, err)
	}
	if _, err := s.Link(ctx, aliasID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("dry-run wrote link: %v", err)
	}

	// [R-04][I-04] 本実行で登録され、既存参照関数でも見える
	created, err := s.AdminLink(ctx, baseEmail, aliasEmail, false)
	if err != nil || created.BaseID != baseID || created.LoginID != aliasID || created.Email != aliasEmail {
		t.Fatalf("admin link: %#v %v", created, err)
	}
	linked, err := s.LinkedAccounts(ctx, baseID)
	if err != nil || len(linked) != 1 || linked[0].LoginID != aliasID {
		t.Fatalf("LinkedAccounts mismatch: %#v %v", linked, err)
	}
	if ok, err := s.HasLinkedEmail(ctx, baseID, aliasEmail); err != nil || !ok {
		t.Fatalf("HasLinkedEmail: %v %v", ok, err)
	}

	// [I-03][E-04] 同一ペアの再登録は ErrLinkRejected（Q4=B）
	if _, err := s.AdminLink(ctx, baseEmail, aliasEmail, false); !errors.Is(err, ErrLinkRejected) {
		t.Fatalf("duplicate link: got %v, want ErrLinkRejected", err)
	}

	// [I-02] チェーン・循環・自己リンクを拒否
	otherID, otherEmail := putUserSession("other")
	if _, err := s.AdminLink(ctx, aliasEmail, otherEmail, false); !errors.Is(err, ErrLinkRejected) {
		t.Fatalf("chain from linked account: got %v, want ErrLinkRejected", err)
	}
	if _, err := s.AdminLink(ctx, otherEmail, baseEmail, false); !errors.Is(err, ErrLinkRejected) {
		t.Fatalf("linking base account: got %v, want ErrLinkRejected", err)
	}
	if _, err := s.AdminLink(ctx, otherEmail, aliasEmail, false); !errors.Is(err, ErrLinkRejected) {
		t.Fatalf("re-linking alias to another base: got %v, want ErrLinkRejected", err)
	}

	// [I-01][E-03] 上限 5 件を超えると ErrLinkLimit
	for i := 1; i < MaxLinkedAccounts; i++ {
		_, email := putUserSession(fmt.Sprintf("extra-%d", i))
		if _, err := s.AdminLink(ctx, baseEmail, email, false); err != nil {
			t.Fatalf("extra link %d: %v", i, err)
		}
	}
	_, sixthEmail := putUserSession("sixth")
	if _, err := s.AdminLink(ctx, baseEmail, sixthEmail, false); !errors.Is(err, ErrLinkLimit) {
		t.Fatalf("sixth link: got %v, want ErrLinkLimit", err)
	}

	// [R-06] base 指定の一覧は上限5件・CreatedAt昇順
	list, err := s.AdminListLinks(ctx, baseEmail)
	if err != nil || len(list) != MaxLinkedAccounts {
		t.Fatalf("list: len=%d err=%v", len(list), err)
	}
	for i := 1; i < len(list); i++ {
		if list[i].CreatedAt.Before(list[i-1].CreatedAt) {
			t.Fatalf("list not sorted by CreatedAt: %#v", list)
		}
	}

	// [R-05] dryRun 解除では消えず、本実行解除後は ErrNotFound
	unPreview, err := s.AdminUnlink(ctx, aliasEmail, true)
	if err != nil || unPreview.LoginID != aliasID {
		t.Fatalf("dry-run unlink: %#v %v", unPreview, err)
	}
	if _, err := s.Link(ctx, aliasID); err != nil {
		t.Fatalf("dry-run unlink deleted record: %v", err)
	}
	if _, err := s.AdminUnlink(ctx, aliasEmail, false); err != nil {
		t.Fatalf("unlink: %v", err)
	}
	if _, err := s.Link(ctx, aliasID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("link survived unlink: %v", err)
	}

	// [E-05] 未登録リンク解除は ErrNotFound
	if _, err := s.AdminUnlink(ctx, otherID, false); !errors.Is(err, ErrNotFound) {
		t.Fatalf("unlink missing: got %v, want ErrNotFound", err)
	}
}

// 未ログインの alias メールを事前登録し、初回ログイン時に account_links へ確定・解除できること
func TestAdminLinkPendingAliasClaimAndUnlink(t *testing.T) {
	s := linkStore(t)
	ctx := context.Background()
	prefix := Hash(RandomToken())[:8]

	baseID := testHexID(prefix + "-base")
	baseEmail := "base-" + prefix + "@example.com"
	if err := s.PutSession(ctx, RandomToken(), Session{
		LoginID:   baseID,
		Email:     baseEmail,
		User:      User{ID: baseID, Name: "base"},
		CSRF:      RandomToken(),
		ExpiresAt: time.Now().Add(time.Hour),
	}); err != nil {
		t.Fatal(err)
	}

	unseenEmail := "unseen-" + prefix + "@example.jp"
	unseenID := testHexID(prefix + "-unseen")

	// dry-run は admin_email_links に書き込まない
	preview, err := s.AdminLink(ctx, baseEmail, unseenEmail, true)
	if err != nil || preview.BaseID != baseID || preview.LoginID != "" || preview.Email != unseenEmail {
		t.Fatalf("pending dry-run: %#v %v", preview, err)
	}
	if list, err := s.AdminListLinks(ctx, baseEmail); err != nil || len(list) != 0 {
		t.Fatalf("pending dry-run wrote doc: %#v %v", list, err)
	}

	// 本実行で事前登録される（LoginID は空）
	created, err := s.AdminLink(ctx, baseEmail, unseenEmail, false)
	if err != nil || created.BaseID != baseID || created.LoginID != "" || created.Email != unseenEmail {
		t.Fatalf("pending create: %#v %v", created, err)
	}
	// 重複登録は ErrLinkRejected（Q4=B）
	if _, err := s.AdminLink(ctx, baseEmail, unseenEmail, false); !errors.Is(err, ErrLinkRejected) {
		t.Fatalf("duplicate pending link: got %v, want ErrLinkRejected", err)
	}
	// list に事前登録として含まれる
	list, err := s.AdminListLinks(ctx, baseEmail)
	if err != nil || len(list) != 1 || list[0].LoginID != "" || list[0].Email != unseenEmail {
		t.Fatalf("list with pending: %#v %v", list, err)
	}

	// 初回ログインで ClaimAdminEmailLink が呼ばれると account_links へ確定し事前登録は消える
	claimed, err := s.ClaimAdminEmailLink(ctx, unseenID, strings.ToUpper(unseenEmail))
	if err != nil || claimed.LoginID != unseenID || claimed.BaseID != baseID || claimed.Email != unseenEmail {
		t.Fatalf("claim pending: %#v %v", claimed, err)
	}
	got, err := s.Link(ctx, unseenID)
	if err != nil || got.BaseID != baseID || got.Email != unseenEmail {
		t.Fatalf("link after claim: %#v %v", got, err)
	}
	if list, err := s.AdminListLinks(ctx, baseEmail); err != nil || len(list) != 1 || list[0].LoginID != unseenID {
		t.Fatalf("list after claim should contain only finalized link: %#v %v", list, err)
	}

	// 事前登録の解除と上限 5 件カウント
	pendingToUnlink := "unlink-" + prefix + "@example.jp"
	if _, err := s.AdminLink(ctx, baseEmail, pendingToUnlink, false); err != nil {
		t.Fatalf("second pending: %v", err)
	}
	if removed, err := s.AdminUnlink(ctx, pendingToUnlink, false); err != nil || removed.LoginID != "" || removed.Email != pendingToUnlink {
		t.Fatalf("unlink pending: %#v %v", removed, err)
	}
	if _, err := s.AdminUnlink(ctx, pendingToUnlink, false); !errors.Is(err, ErrNotFound) {
		t.Fatalf("second unlink pending: got %v, want ErrNotFound", err)
	}
	for i := 1; i < MaxLinkedAccounts; i++ {
		if _, err := s.AdminLink(ctx, baseEmail, fmt.Sprintf("p%d-%s@example.jp", i, prefix), false); err != nil {
			t.Fatalf("fill pending %d: %v", i, err)
		}
	}
	if _, err := s.AdminLink(ctx, baseEmail, "over-"+prefix+"@example.jp", false); !errors.Is(err, ErrLinkLimit) {
		t.Fatalf("over limit with pending: got %v, want ErrLinkLimit", err)
	}
}
