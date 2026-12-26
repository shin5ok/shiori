package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"regexp"
	"strings"
	"time"

	"cloud.google.com/go/firestore"
	"my-bookmark/internal/store"
)

// adminLinkStore は CLI が利用する最小限の名寄せ管理インターフェース。
type adminLinkStore interface {
	AdminLink(ctx context.Context, baseInput, aliasInput string, dryRun bool) (store.AccountLink, error)
	AdminUnlink(ctx context.Context, aliasInput string, dryRun bool) (store.AccountLink, error)
	AdminListLinks(ctx context.Context, baseInput string) ([]store.AccountLink, error)
}

type storeOpener func(ctx context.Context, project string) (adminLinkStore, func(), error)

var (
	cliLoginIDPattern = regexp.MustCompile(`^[a-f0-9]{64}$`)
	cliEmailPattern   = regexp.MustCompile(`^[a-z0-9][a-z0-9._%+\-]*@[a-z0-9][a-z0-9.\-]*\.[a-z]{2,}$`)
)

func openFirestoreStore(ctx context.Context, project string) (adminLinkStore, func(), error) {
	client, err := firestore.NewClient(ctx, project)
	if err != nil {
		return nil, nil, err
	}
	return store.New(client), func() { _ = client.Close() }, nil
}

func main() {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	if err := run(ctx, os.Args[1:], openFirestoreStore, os.Stdout, os.Stderr); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

func printUsage(w io.Writer) {
	fmt.Fprintln(w, "Usage:")
	fmt.Fprintln(w, "  link-accounts --project=PROJECT link   --base=EMAIL_OR_ID --alias=EMAIL_OR_ID [--dry-run]")
	fmt.Fprintln(w, "  link-accounts --project=PROJECT unlink --alias=EMAIL_OR_ID [--dry-run]")
	fmt.Fprintln(w, "  link-accounts --project=PROJECT list   [--base=EMAIL_OR_ID]")
}

func validIdentifier(raw string) (string, bool) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" || strings.ContainsAny(trimmed, "\r\n") {
		return "", false
	}
	if cliLoginIDPattern.MatchString(trimmed) {
		return trimmed, true
	}
	lower := strings.ToLower(trimmed)
	if len(lower) <= 254 && cliEmailPattern.MatchString(lower) {
		return lower, true
	}
	return "", false
}

func formatStoreError(err error) error {
	switch {
	case errors.Is(err, store.ErrLinkLimit):
		return fmt.Errorf("名寄せの上限（%d件）に達しています: %w", store.MaxLinkedAccounts, err)
	case errors.Is(err, store.ErrLinkRejected):
		return fmt.Errorf("この組み合わせは名寄せできません（重複・既存リンク・チェーン・曖昧なメール）: %w", err)
	case errors.Is(err, store.ErrNotFound):
		return fmt.Errorf("対象のアカウントまたは名寄せ情報が見つかりません: %w", err)
	case errors.Is(err, store.ErrInvalidLinkInput):
		return fmt.Errorf("入力形式が正しくありません: %w", err)
	default:
		return err
	}
}

func formatLinkIdentity(link store.AccountLink) (loginID, status string) {
	if link.LoginID == "" {
		return "(pending)", "pending"
	}
	return link.LoginID, "linked"
}

func run(ctx context.Context, args []string, open storeOpener, stdout, stderr io.Writer) error {
	global := flag.NewFlagSet("link-accounts", flag.ContinueOnError)
	global.SetOutput(stderr)
	project := global.String("project", "", "Google Cloud project ID")
	if err := global.Parse(args); err != nil {
		printUsage(stderr)
		return err
	}
	if strings.TrimSpace(*project) == "" {
		printUsage(stderr)
		return errors.New("--project is required")
	}
	rest := global.Args()
	if len(rest) == 0 {
		printUsage(stderr)
		return errors.New("command is required (link, unlink, or list)")
	}
	cmd := rest[0]
	subArgs := rest[1:]

	switch cmd {
	case "link":
		fs := flag.NewFlagSet("link", flag.ContinueOnError)
		fs.SetOutput(stderr)
		base := fs.String("base", "", "base account email or 64-char login ID")
		alias := fs.String("alias", "", "alias account email or 64-char login ID")
		dryRun := fs.Bool("dry-run", false, "show planned change without writing to Firestore")
		if err := fs.Parse(subArgs); err != nil {
			printUsage(stderr)
			return err
		}
		if fs.NArg() != 0 {
			printUsage(stderr)
			return fmt.Errorf("unexpected arguments: %v", fs.Args())
		}
		normBase, ok := validIdentifier(*base)
		if !ok {
			return errors.New("link requires a valid --base email or 64-char login ID")
		}
		normAlias, ok := validIdentifier(*alias)
		if !ok {
			return errors.New("link requires a valid --alias email or 64-char login ID")
		}
		if normBase == normAlias {
			return errors.New("--base and --alias must be different accounts")
		}
		db, cleanup, err := open(ctx, strings.TrimSpace(*project))
		if err != nil {
			return err
		}
		defer cleanup()
		link, err := db.AdminLink(ctx, *base, *alias, *dryRun)
		if err != nil {
			return formatStoreError(err)
		}
		loginID, status := formatLinkIdentity(link)
		fmt.Fprintf(stdout, "linked base_id=%s login_id=%s email=%s status=%s dry-run=%t\n", link.BaseID, loginID, link.Email, status, *dryRun)
		return nil

	case "unlink":
		fs := flag.NewFlagSet("unlink", flag.ContinueOnError)
		fs.SetOutput(stderr)
		alias := fs.String("alias", "", "alias account email or 64-char login ID")
		dryRun := fs.Bool("dry-run", false, "show planned deletion without writing to Firestore")
		if err := fs.Parse(subArgs); err != nil {
			printUsage(stderr)
			return err
		}
		if fs.NArg() != 0 {
			printUsage(stderr)
			return fmt.Errorf("unexpected arguments: %v", fs.Args())
		}
		if _, ok := validIdentifier(*alias); !ok {
			return errors.New("unlink requires a valid --alias email or 64-char login ID")
		}
		db, cleanup, err := open(ctx, strings.TrimSpace(*project))
		if err != nil {
			return err
		}
		defer cleanup()
		link, err := db.AdminUnlink(ctx, *alias, *dryRun)
		if err != nil {
			return formatStoreError(err)
		}
		loginID, status := formatLinkIdentity(link)
		fmt.Fprintf(stdout, "unlinked base_id=%s login_id=%s email=%s status=%s dry-run=%t\n", link.BaseID, loginID, link.Email, status, *dryRun)
		return nil

	case "list":
		fs := flag.NewFlagSet("list", flag.ContinueOnError)
		fs.SetOutput(stderr)
		base := fs.String("base", "", "optional base account email or 64-char login ID filter")
		if err := fs.Parse(subArgs); err != nil {
			printUsage(stderr)
			return err
		}
		if fs.NArg() != 0 {
			printUsage(stderr)
			return fmt.Errorf("unexpected arguments: %v", fs.Args())
		}
		if strings.TrimSpace(*base) != "" {
			if _, ok := validIdentifier(*base); !ok {
				return errors.New("--base must be a valid email or 64-char login ID")
			}
		}
		db, cleanup, err := open(ctx, strings.TrimSpace(*project))
		if err != nil {
			return err
		}
		defer cleanup()
		links, err := db.AdminListLinks(ctx, *base)
		if err != nil {
			return formatStoreError(err)
		}
		if len(links) == 0 {
			fmt.Fprintln(stdout, "名寄せはありません")
			return nil
		}
		for _, link := range links {
			loginID, status := formatLinkIdentity(link)
			fmt.Fprintf(stdout, "base_id=%s login_id=%s email=%s status=%s created_at=%s\n",
				link.BaseID, loginID, link.Email, status, link.CreatedAt.UTC().Format(time.RFC3339))
		}
		return nil

	default:
		printUsage(stderr)
		return fmt.Errorf("unknown command %q (expected link, unlink, or list)", cmd)
	}
}
