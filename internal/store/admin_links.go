package store

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"time"

	"cloud.google.com/go/firestore"
)

// ErrInvalidLinkInput は管理者名寄せの入力形式が不正な場合に返される。
var ErrInvalidLinkInput = errors.New("invalid account link input")

var (
	adminLoginIDPattern = regexp.MustCompile(`^[a-f0-9]{64}$`)
	adminEmailPattern   = regexp.MustCompile(`^[a-z0-9][a-z0-9._%+\-]*@[a-z0-9][a-z0-9.\-]*\.[a-z]{2,}$`)
)

// parseAccountIdentifier は入力を 64 桁の loginID または正規化済みメールアドレスとして検証する。
func parseAccountIdentifier(input string) (loginID, email string, err error) {
	trimmed := strings.TrimSpace(input)
	if trimmed == "" || strings.ContainsAny(trimmed, "\r\n") {
		return "", "", fmt.Errorf("%w: empty or multiline identifier", ErrInvalidLinkInput)
	}
	if adminLoginIDPattern.MatchString(trimmed) {
		return trimmed, "", nil
	}
	normalized := strings.ToLower(trimmed)
	if len(normalized) <= 254 && adminEmailPattern.MatchString(normalized) {
		return "", normalized, nil
	}
	return "", "", fmt.Errorf("%w: %q is neither a valid email nor a 64-char login ID", ErrInvalidLinkInput, trimmed)
}

func uniqueID(ids map[string]struct{}) (string, error) {
	if len(ids) == 0 {
		return "", ErrNotFound
	}
	if len(ids) > 1 {
		return "", fmt.Errorf("%w: multiple accounts match this email", ErrLinkRejected)
	}
	for id := range ids {
		return id, nil
	}
	return "", ErrNotFound
}

// ResolveLoginID はメールアドレスまたは 64 桁 loginID から一意の loginID を解決する。
// 既存の sessions -> account_links -> api_tokens の順で参照し、未ログイン等は ErrNotFound を返す。
func (s *Store) ResolveLoginID(ctx context.Context, identifier string) (string, string, error) {
	id, email, err := parseAccountIdentifier(identifier)
	if err != nil {
		return "", "", err
	}
	if id != "" {
		return id, "", nil
	}
	// 1. sessions から解決（未期限切れを優先し、なければ期限切れを含めて一意判定）
	sessDocs, err := s.client.Collection("sessions").Where("email", "==", email).Documents(ctx).GetAll()
	if err != nil {
		return "", "", err
	}
	now := time.Now()
	liveIDs := map[string]struct{}{}
	allIDs := map[string]struct{}{}
	for _, d := range sessDocs {
		var sess Session
		if err := d.DataTo(&sess); err != nil {
			return "", "", err
		}
		candidate := sess.LoginID
		if candidate == "" {
			candidate = sess.User.ID
		}
		if !adminLoginIDPattern.MatchString(candidate) {
			continue
		}
		allIDs[candidate] = struct{}{}
		if sess.ExpiresAt.After(now) {
			liveIDs[candidate] = struct{}{}
		}
	}
	if len(liveIDs) > 0 {
		resolved, err := uniqueID(liveIDs)
		return resolved, email, err
	}
	if len(allIDs) > 0 {
		resolved, err := uniqueID(allIDs)
		return resolved, email, err
	}

	// 2. 既に名寄せ済みのアカウントは account_links から確実に特定する
	linkDocs, err := s.links().Where("email", "==", email).Documents(ctx).GetAll()
	if err != nil {
		return "", "", err
	}
	linkIDs := map[string]struct{}{}
	for _, d := range linkDocs {
		if adminLoginIDPattern.MatchString(d.Ref.ID) {
			linkIDs[d.Ref.ID] = struct{}{}
		}
	}
	if len(linkIDs) > 0 {
		resolved, err := uniqueID(linkIDs)
		return resolved, email, err
	}

	// 3. api_tokens のみ残っている場合のフォールバック
	tokDocs, err := s.client.Collection("api_tokens").Where("email", "==", email).Documents(ctx).GetAll()
	if err != nil {
		return "", "", err
	}
	tokIDs := map[string]struct{}{}
	for _, d := range tokDocs {
		var tok APIToken
		if err := d.DataTo(&tok); err != nil {
			return "", "", err
		}
		if adminLoginIDPattern.MatchString(tok.User.ID) {
			tokIDs[tok.User.ID] = struct{}{}
		}
	}
	resolved, err := uniqueID(tokIDs)
	return resolved, email, err
}

func (s *Store) lookupEmailByLoginID(ctx context.Context, loginID string) (string, error) {
	docs, err := s.client.Collection("sessions").Where("login_id", "==", loginID).Limit(5).Documents(ctx).GetAll()
	if err != nil {
		return "", err
	}
	for _, d := range docs {
		var sess Session
		if err := d.DataTo(&sess); err != nil {
			return "", err
		}
		if email := normalizeEmail(sess.Email); adminEmailPattern.MatchString(email) {
			return email, nil
		}
	}
	return "", nil
}

func (s *Store) adminEmailLinks() *firestore.CollectionRef {
	return s.client.Collection("admin_email_links")
}

func (s *Store) linkEmailOrIDCount(tx *firestore.Transaction, baseID string) ([]AccountLink, []AccountLink, error) {
	linkedDocs, err := tx.Documents(s.links().Where("base_id", "==", baseID)).GetAll()
	if err != nil {
		return nil, nil, err
	}
	linked, err := linksOf(linkedDocs)
	if err != nil {
		return nil, nil, err
	}
	pendingDocs, err := tx.Documents(s.adminEmailLinks().Where("base_id", "==", baseID)).GetAll()
	if err != nil {
		return nil, nil, err
	}
	pending := make([]AccountLink, 0, len(pendingDocs))
	for _, d := range pendingDocs {
		var p AccountLink
		if err := d.DataTo(&p); err != nil {
			return nil, nil, err
		}
		p.LoginID = ""
		if p.Email == "" {
			p.Email = d.Ref.ID
		}
		pending = append(pending, p)
	}
	return linked, pending, nil
}

// AdminLink は確認メールなしで管理者操作により account_links を作成する。
// alias が未ログイン等で解決できないメールアドレスの場合は admin_email_links に事前登録し、
// 次回ログイン時に自動で account_links へ確定させる。
// 同一ペアの再登録を含め、既存リンクの上書きは ErrLinkRejected で拒否する。
func (s *Store) AdminLink(ctx context.Context, baseInput, aliasInput string, dryRun bool) (AccountLink, error) {
	baseParsedID, baseParsedEmail, err := parseAccountIdentifier(baseInput)
	if err != nil {
		return AccountLink{}, fmt.Errorf("base: %w", err)
	}
	aliasParsedID, aliasParsedEmail, err := parseAccountIdentifier(aliasInput)
	if err != nil {
		return AccountLink{}, fmt.Errorf("alias: %w", err)
	}
	if (baseParsedID != "" && baseParsedID == aliasParsedID) || (baseParsedEmail != "" && baseParsedEmail == aliasParsedEmail) {
		return AccountLink{}, fmt.Errorf("%w: base and alias must be different accounts", ErrInvalidLinkInput)
	}

	baseID, baseEmail, err := s.ResolveLoginID(ctx, baseInput)
	if err != nil {
		return AccountLink{}, fmt.Errorf("resolve base account: %w", err)
	}
	aliasID, aliasEmail, err := s.ResolveLoginID(ctx, aliasInput)
	pendingByEmail := false
	if errors.Is(err, ErrNotFound) && aliasParsedEmail != "" {
		// alias が未ログイン等で未登録でもメールアドレスで事前登録できるようにする。
		pendingByEmail = true
		aliasEmail = aliasParsedEmail
	} else if err != nil {
		return AccountLink{}, fmt.Errorf("resolve alias account: %w", err)
	}
	if baseEmail != "" && aliasEmail != "" && baseEmail == aliasEmail {
		return AccountLink{}, fmt.Errorf("%w: base and alias must be different accounts", ErrInvalidLinkInput)
	}
	if !pendingByEmail && baseID == aliasID {
		return AccountLink{}, fmt.Errorf("%w: base and alias resolve to the same login ID", ErrInvalidLinkInput)
	}
	if !pendingByEmail && aliasEmail == "" {
		aliasEmail, err = s.lookupEmailByLoginID(ctx, aliasID)
		if err != nil {
			return AccountLink{}, err
		}
		if aliasEmail == "" {
			return AccountLink{}, fmt.Errorf("%w: alias email could not be resolved from sessions; pass email address", ErrLinkRejected)
		}
	}

	var result AccountLink
	err = s.client.RunTransaction(ctx, func(ctx context.Context, tx *firestore.Transaction) error {
		// base 自身が既に名寄せ先になっているチェーン登録を防止する。
		baseDoc, err := tx.Get(s.links().Doc(baseID))
		if err == nil && baseDoc.Exists() {
			return ErrLinkRejected
		}
		if err != nil && !missing(err) {
			return err
		}
		// 事前登録の重複を防止する。
		pendingRef := s.adminEmailLinks().Doc(aliasEmail)
		pendingDoc, err := tx.Get(pendingRef)
		if err == nil && pendingDoc.Exists() {
			return ErrLinkRejected
		}
		if err != nil && !missing(err) {
			return err
		}
		if !pendingByEmail {
			aliasDoc, err := tx.Get(s.links().Doc(aliasID))
			if err == nil && aliasDoc.Exists() {
				return ErrLinkRejected
			}
			if err != nil && !missing(err) {
				return err
			}
			owned, err := tx.Documents(s.links().Where("base_id", "==", aliasID).Limit(1)).GetAll()
			if err != nil {
				return err
			}
			if len(owned) > 0 {
				return ErrLinkRejected
			}
			ownedPending, err := tx.Documents(s.adminEmailLinks().Where("base_id", "==", aliasID).Limit(1)).GetAll()
			if err != nil {
				return err
			}
			if len(ownedPending) > 0 {
				return ErrLinkRejected
			}
		} else {
			sameEmailDocs, err := tx.Documents(s.links().Where("email", "==", aliasEmail).Limit(1)).GetAll()
			if err != nil {
				return err
			}
			if len(sameEmailDocs) > 0 {
				return ErrLinkRejected
			}
		}
		linked, pending, err := s.linkEmailOrIDCount(tx, baseID)
		if err != nil {
			return err
		}
		if len(linked)+len(pending) >= MaxLinkedAccounts {
			return ErrLinkLimit
		}
		for _, link := range linked {
			if link.Email == aliasEmail {
				return ErrLinkRejected
			}
		}
		for _, link := range pending {
			if link.Email == aliasEmail {
				return ErrLinkRejected
			}
		}
		result = AccountLink{
			LoginID:   aliasID,
			BaseID:    baseID,
			Email:     aliasEmail,
			CreatedAt: time.Now().UTC(),
		}
		if dryRun {
			return nil
		}
		if pendingByEmail {
			result.LoginID = ""
			return tx.Create(pendingRef, result)
		}
		return tx.Create(s.links().Doc(aliasID), result)
	})
	return result, err
}

// ClaimAdminEmailLink はログイン時の検証済みメールに対応する事前登録名寄せを
// account_links/{loginID} へ確定し、事前登録ドキュメントを削除する。
func (s *Store) ClaimAdminEmailLink(ctx context.Context, loginID, email string) (AccountLink, error) {
	email = normalizeEmail(email)
	if !adminLoginIDPattern.MatchString(loginID) || email == "" || !adminEmailPattern.MatchString(email) {
		return AccountLink{}, ErrNotFound
	}
	var claimed AccountLink
	err := s.client.RunTransaction(ctx, func(ctx context.Context, tx *firestore.Transaction) error {
		pendingRef := s.adminEmailLinks().Doc(email)
		pd, err := tx.Get(pendingRef)
		if err != nil {
			return normalizeError(err)
		}
		var pending AccountLink
		if err := pd.DataTo(&pending); err != nil {
			return err
		}
		if !adminLoginIDPattern.MatchString(pending.BaseID) {
			return ErrLinkRejected
		}
		// 既存リンクがある場合は上書きせずそのまま返す。
		existingDoc, err := tx.Get(s.links().Doc(loginID))
		if err == nil && existingDoc.Exists() {
			if err := existingDoc.DataTo(&claimed); err != nil {
				return err
			}
			claimed.LoginID = loginID
			return nil
		}
		if err != nil && !missing(err) {
			return err
		}
		if loginID == pending.BaseID {
			return ErrLinkRejected
		}
		baseDoc, err := tx.Get(s.links().Doc(pending.BaseID))
		if err == nil && baseDoc.Exists() {
			return ErrLinkRejected
		}
		if err != nil && !missing(err) {
			return err
		}
		owned, err := tx.Documents(s.links().Where("base_id", "==", loginID).Limit(1)).GetAll()
		if err != nil {
			return err
		}
		if len(owned) > 0 {
			return ErrLinkRejected
		}
		linkedDocs, err := tx.Documents(s.links().Where("base_id", "==", pending.BaseID)).GetAll()
		if err != nil {
			return err
		}
		if len(linkedDocs) >= MaxLinkedAccounts {
			return ErrLinkLimit
		}
		createdAt := pending.CreatedAt
		if createdAt.IsZero() {
			createdAt = time.Now().UTC()
		}
		claimed = AccountLink{
			LoginID:   loginID,
			BaseID:    pending.BaseID,
			Email:     email,
			CreatedAt: createdAt,
		}
		if err := tx.Create(s.links().Doc(loginID), claimed); err != nil {
			return err
		}
		return tx.Delete(pendingRef)
	})
	return claimed, err
}

// AdminUnlink はメールアドレスまたは loginID で指定した名寄せ（事前登録含む）を解除する。
func (s *Store) AdminUnlink(ctx context.Context, aliasInput string, dryRun bool) (AccountLink, error) {
	loginID, email, err := parseAccountIdentifier(aliasInput)
	if err != nil {
		return AccountLink{}, fmt.Errorf("alias: %w", err)
	}
	var removed AccountLink
	err = s.client.RunTransaction(ctx, func(ctx context.Context, tx *firestore.Transaction) error {
		var targetDoc *firestore.DocumentSnapshot
		isPending := false
		if loginID != "" {
			d, err := tx.Get(s.links().Doc(loginID))
			if err != nil {
				return normalizeError(err)
			}
			targetDoc = d
		} else {
			docs, err := tx.Documents(s.links().Where("email", "==", email)).GetAll()
			if err != nil {
				return err
			}
			if len(docs) > 1 {
				return fmt.Errorf("%w: multiple links match email %q", ErrLinkRejected, email)
			}
			if len(docs) == 1 {
				targetDoc = docs[0]
			} else {
				pd, err := tx.Get(s.adminEmailLinks().Doc(email))
				if err != nil {
					return normalizeError(err)
				}
				targetDoc = pd
				isPending = true
			}
		}
		if err := targetDoc.DataTo(&removed); err != nil {
			return err
		}
		if isPending {
			removed.LoginID = ""
			if removed.Email == "" {
				removed.Email = targetDoc.Ref.ID
			}
		} else {
			removed.LoginID = targetDoc.Ref.ID
		}
		if dryRun {
			return nil
		}
		return tx.Delete(targetDoc.Ref)
	})
	return removed, err
}

// AdminListLinks は名寄せ一覧（事前登録含む）を CreatedAt 昇順で返す。
// 事前登録エントリは LoginID が空文字になる。baseInput を指定すると該当ベース配下に絞り込む。
func (s *Store) AdminListLinks(ctx context.Context, baseInput string) ([]AccountLink, error) {
	var linkQuery, pendingQuery firestore.Query
	if strings.TrimSpace(baseInput) == "" {
		linkQuery = s.links().Query
		pendingQuery = s.adminEmailLinks().Query
	} else {
		baseID, _, err := s.ResolveLoginID(ctx, baseInput)
		if err != nil {
			return nil, fmt.Errorf("resolve base account: %w", err)
		}
		linkQuery = s.links().Where("base_id", "==", baseID)
		pendingQuery = s.adminEmailLinks().Where("base_id", "==", baseID)
	}
	linkDocs, err := linkQuery.Documents(ctx).GetAll()
	if err != nil {
		return nil, err
	}
	out, err := linksOf(linkDocs)
	if err != nil {
		return nil, err
	}
	pendingDocs, err := pendingQuery.Documents(ctx).GetAll()
	if err != nil {
		return nil, err
	}
	for _, d := range pendingDocs {
		var p AccountLink
		if err := d.DataTo(&p); err != nil {
			return nil, err
		}
		p.LoginID = ""
		if p.Email == "" {
			p.Email = d.Ref.ID
		}
		out = append(out, p)
	}
	sortLinksByCreatedAt(out)
	return out, nil
}

func sortLinksByCreatedAt(links []AccountLink) {
	for i := 1; i < len(links); i++ {
		for j := i; j > 0 && links[j].CreatedAt.Before(links[j-1].CreatedAt); j-- {
			links[j], links[j-1] = links[j-1], links[j]
		}
	}
}
