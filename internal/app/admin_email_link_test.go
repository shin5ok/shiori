package app

import (
	"context"
	"errors"
	"net/http"
	"testing"

	"my-bookmark/internal/iap"
	"my-bookmark/internal/store"
)

type claimLinkDB struct {
	*linkDB
	pending  map[string]store.AccountLink
	claimErr error
	claims   int
}

func newClaimLinkDB() *claimLinkDB {
	return &claimLinkDB{
		linkDB:  newLinkDB(),
		pending: map[string]store.AccountLink{},
	}
}

func (d *claimLinkDB) ClaimAdminEmailLink(_ context.Context, loginID, email string) (store.AccountLink, error) {
	d.claims++
	if d.claimErr != nil {
		return store.AccountLink{}, d.claimErr
	}
	p, ok := d.pending[email]
	if !ok {
		return store.AccountLink{}, store.ErrNotFound
	}
	delete(d.pending, email)
	link := store.AccountLink{LoginID: loginID, BaseID: p.BaseID, Email: email}
	d.links[loginID] = link
	return link, nil
}

func TestPendingAdminEmailLinkAutoClaimsOnIAPLogin(t *testing.T) {
	list, err := iap.ParseAllowlist([]byte("domains: [data-cloud.jp]"))
	if err != nil {
		t.Fatal(err)
	}
	db := newClaimLinkDB()
	a, err := New(Config{
		Env:          "production",
		BaseURL:      "https://bookmark.example",
		IAPAudience:  "/projects/123/global/backendServices/987654321",
		IAPAllowlist: list,
	}, db, nil)
	if err != nil {
		t.Fatal(err)
	}
	baseID := store.Hash("https://accounts.google.com|base-sub")
	aliasID := store.Hash("https://accounts.google.com|alias-sub")
	db.pending["alias@example.jp"] = store.AccountLink{BaseID: baseID, Email: "alias@example.jp"}

	alias := &linkClient{app: a, cookies: map[string]*http.Cookie{}, email: "alias@example.jp", subject: "alias-sub"}
	w := alias.do(t, "GET", "/", nil)
	if w.Code != http.StatusOK || db.listed != baseID {
		t.Fatalf("status=%d listed=%q want base=%q", w.Code, db.listed, baseID)
	}
	if db.links[aliasID].BaseID != baseID {
		t.Fatalf("pending link was not finalized: %#v", db.links)
	}
	if len(db.pending) != 0 {
		t.Fatalf("pending link was not deleted: %#v", db.pending)
	}

	// 次回リクエストは確定済み account_links から解決される
	before := db.claims
	if w = alias.do(t, "GET", "/", nil); w.Code != http.StatusOK || db.listed != baseID || db.claims != before {
		t.Fatalf("second request: status=%d listed=%q claims=%d->%d", w.Code, db.listed, before, db.claims)
	}
}

func TestResolveLoginForEmailGuardsAndErrors(t *testing.T) {
	db := newClaimLinkDB()
	a := &App{db: db}
	loginID := store.Hash("user")
	db.pending["alias@example.jp"] = store.AccountLink{BaseID: store.Hash("base"), Email: "alias@example.jp"}

	// 未検証（空）メールでは事前登録を取得しない
	base, _, linked, err := a.resolveLoginForEmail(context.Background(), loginID, "   ")
	if err != nil || linked || base != loginID || db.claims != 0 {
		t.Fatalf("empty email claimed pending link: base=%q linked=%t err=%v claims=%d", base, linked, err, db.claims)
	}

	// ErrLinkRejected / ErrLinkLimit は警告のみで通常ログインに倒す
	db.claimErr = store.ErrLinkLimit
	base, _, linked, err = a.resolveLoginForEmail(context.Background(), loginID, "alias@example.jp")
	if err != nil || linked || base != loginID {
		t.Fatalf("limit error should fall back to unlinked: base=%q linked=%t err=%v", base, linked, err)
	}

	// 一時障害はそのままエラーを返す
	boom := errors.New("firestore unavailable")
	db.claimErr = boom
	if _, _, _, err = a.resolveLoginForEmail(context.Background(), loginID, "alias@example.jp"); !errors.Is(err, boom) {
		t.Fatalf("expected transient error %v, got %v", boom, err)
	}
}
