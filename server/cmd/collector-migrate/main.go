// Offline, repeatable migration from the legacy collector. Never prints secrets.
package main

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"os"
	"strings"
	"time"

	"github.com/ai-employee-platform/server/internal/auth"
	"github.com/ai-employee-platform/server/internal/collector"
	"github.com/ai-employee-platform/server/internal/config"
	"github.com/ai-employee-platform/server/internal/database"
	"github.com/ai-employee-platform/server/internal/feishu"
	"github.com/ai-employee-platform/server/internal/secret"
	"github.com/ai-employee-platform/server/internal/statepg"
	_ "github.com/jackc/pgx/v5/stdlib"
	"golang.org/x/crypto/bcrypt"
)

func main() {
	if err := run(); err != nil {
		fmt.Fprintln(os.Stderr, "Migration stopped:", err)
		os.Exit(1)
	}
}
func run() error {
	root := flag.String("source", "/legacy", "legacy directory, mounted read-only")
	probe := flag.Bool("probe", false, "preview old targets in isolated memory using current platform app")
	checks := flag.String("checks", "", "JSONL probe result used to mark unavailable targets")
	apply := flag.Bool("apply", false, "create accounts and import configurations")
	offline := flag.Bool("offline-confirmed", false, "all control-plane processes are stopped")
	activate := flag.Bool("activate", false, "enable imported scan targets; initial scans establish baselines")
	clearWebhooksExcept := flag.String("clear-webhooks-except", "", "offline maintenance: clear only bot webhook credentials, preserving this username")
	verifyOwner := flag.String("verify-owner", "", "read-only previews for this migrated username")
	flag.Parse()
	if (*clearWebhooksExcept != "" || *apply || *activate || (*verifyOwner != "" && !*probe)) && !*offline {
		return errors.New("stop the control plane and supply --offline-confirmed")
	}
	b, err := collector.ReadLegacyBundle(*root)
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(context.Background(), 45*time.Minute)
	defer cancel()
	conn, err := sql.Open("pgx", config.LoadDatabaseDSN())
	if err != nil {
		return err
	}
	defer conn.Close()
	if err = conn.PingContext(ctx); err != nil {
		return errors.New("database unavailable")
	}
	// Serialize migration processes, including account creation and vault writes.
	lock, err := conn.Conn(ctx)
	if err != nil {
		return err
	}
	defer lock.Close()
	if _, err = lock.ExecContext(ctx, `SELECT pg_advisory_lock(819428633)`); err != nil {
		return err
	}
	defer lock.ExecContext(context.Background(), `SELECT pg_advisory_unlock(819428633)`)
	users := (&database.DB{SQL: conn}).NewUserStore()
	dir := os.Getenv("AIE_SECRET_DIR")
	if dir == "" {
		dir = "/data/secrets"
	}
	vault, err := secret.NewFileVault(dir)
	if err != nil {
		return err
	}
	manager := secret.NewManager(vault, secret.NewPostgresBindings(conn), nil)
	if err = manager.SetMetadataStore(ctx, statepg.New(conn, "secret.metadata")); err != nil {
		return err
	}
	var platform feishu.Config
	for _, ref := range vault.List() {
		if ref.Name == "feishu.config_data" {
			raw, e := vault.Get(ref.ID)
			if e != nil {
				return e
			}
			if e = json.Unmarshal([]byte(raw), &platform); e != nil {
				return e
			}
		}
	}
	svc := collector.NewService(collector.NewPostgresStore(conn), manager)
	svc.PlatformApp = func() (string, string, error) {
		c := platform
		if !c.Enabled {
			return "", "", errors.New("统一飞书应用未启用")
		}
		key, err := vault.Get(c.AppSecretRef)
		return c.AppID, key, err
	}
	svc.UserActive = func(ctx context.Context, id string) bool {
		u, err := users.FindByID(ctx, id)
		return err == nil && u != nil && u.Status == auth.StatusActive
	}
	if *clearWebhooksExcept != "" {
		keep, e := users.FindByUsername(ctx, *clearWebhooksExcept)
		if e != nil || keep == nil {
			return errors.New("preserved user not found")
		}
		rows, e := conn.QueryContext(ctx, `SELECT owner_id FROM collector_records WHERE kind='profile' AND owner_id <> $1`, keep.ID)
		if e != nil {
			return e
		}
		owners := []string{}
		for rows.Next() {
			var owner string
			if e = rows.Scan(&owner); e != nil {
				rows.Close()
				return e
			}
			owners = append(owners, owner)
		}
		e = rows.Err()
		rows.Close()
		if e != nil {
			return e
		}
		cleared := 0
		for _, owner := range owners {
			changed, e := svc.ClearBotWebhook(ctx, owner)
			if e != nil {
				return e
			}
			if changed {
				cleared++
			}
		}
		return json.NewEncoder(os.Stdout).Encode(map[string]any{"webhooks_cleared": cleared, "profiles_checked": len(owners), "preserved_username": *clearWebhooksExcept})
	}
	if *checks != "" {
		raw, e := os.ReadFile(*checks)
		if e != nil {
			return e
		}
		b.Unavailable = map[string]string{}
		for _, line := range strings.Split(string(raw), "\n") {
			var result struct {
				TargetID string `json:"target_id"`
				OK       *bool  `json:"ok"`
				Error    string `json:"error"`
			}
			if json.Unmarshal([]byte(line), &result) == nil && result.OK != nil && !*result.OK && result.TargetID != "" {
				b.Unavailable[result.TargetID] = "迁移读取检查未通过：" + result.Error
			}
		}
	}
	app, _, err := svc.PlatformApp()
	if err != nil {
		return err
	}
	if *probe {
		memVault, e := secret.NewMemoryVault()
		if e != nil {
			return e
		}
		probeSvc := collector.NewService(collector.NewMemoryStore(), secret.NewManager(memVault, secret.NewMemoryBindings(), nil))
		probeSvc.PlatformApp = svc.PlatformApp
		person := b.People[0]
		if *verifyOwner != "" {
			for _, candidate := range b.People {
				if collector.LegacyUsername(candidate) == *verifyOwner {
					person = candidate
					break
				}
			}
		}
		name := collector.LegacyUsername(person)
		if _, e = probeSvc.ImportLegacyPerson(ctx, name, b, person); e != nil {
			return e
		}
		return verify(ctx, probeSvc, name, name)
	}
	report := map[string]any{"people": len(b.People), "same_feishu_app": app == b.Env["FEISHU_APP_ID"], "applied": *apply, "activated": *activate}
	created, existing, imported, skipped, targets, rules := 0, 0, 0, 0, 0, 0
	existingNames := []string{}
	warnings := []string{}
	if app != b.Env["FEISHU_APP_ID"] {
		warnings = append(warnings, "旧应用与当前统一应用不同；旧 open_id 不导入，需按当前应用检查资源权限")
	}
	for _, p := range b.People {
		name := collector.LegacyUsername(p)
		ts, e := b.Targets(p)
		if e != nil {
			return e
		}
		targets += len(ts)
		rules += len(b.RulesFor(p))
		u, e := users.FindByUsername(ctx, name)
		if e != nil {
			return e
		}
		if u == nil {
			created++
			if *apply {
				hash, e := auth.HashPassword(name + "123456")
				if e != nil {
					return e
				}
				// INSERT, never an upsert: a collision must not reset an existing account.
				tx, e := conn.BeginTx(ctx, nil)
				if e != nil {
					return e
				}
				var id string
				e = tx.QueryRowContext(ctx, `INSERT INTO users(id,username,password_hash,display_name,email,status,created_at,updated_at) VALUES(gen_random_uuid(),$1,$2,$3,$4,'active',now(),now()) RETURNING id::text`, name, hash, collector.LegacyDisplayName(p), collector.LegacyEmail(p)).Scan(&id)
				if e == nil {
					var result sql.Result
					result, e = tx.ExecContext(ctx, `INSERT INTO user_roles(user_id,role_id) SELECT $1::uuid,id FROM roles WHERE name='USER'`, id)
					if e == nil {
						n, _ := result.RowsAffected()
						if n != 1 {
							e = errors.New("USER role missing")
						}
					}
				}
				if e != nil {
					tx.Rollback()
					return fmt.Errorf("create %s failed", name)
				}
				if e = tx.Commit(); e != nil {
					return e
				}
				u, e = users.FindByUsername(ctx, name)
				if e != nil || u == nil {
					return fmt.Errorf("verify %s failed", name)
				}
				if bcrypt.CompareHashAndPassword([]byte(u.PasswordHash), []byte(name+"123456")) != nil || len(u.Roles) != 1 || u.Roles[0] != "USER" {
					return fmt.Errorf("account verification failed: %s", name)
				}
			}
		} else {
			existing++
			existingNames = append(existingNames, name)
		}
		if u != nil && *apply {
			done, e := svc.ImportLegacyPerson(ctx, u.ID, b, p)
			if e != nil {
				return fmt.Errorf("import %s: %w", name, e)
			}
			if done {
				imported++
			} else {
				skipped++
			}
		}
		if u != nil && *activate {
			if e := svc.ActivateLegacyTargets(ctx, u.ID); e != nil {
				return e
			}
		}
	}
	report["new_accounts"], report["existing_accounts"], report["existing_usernames"] = created, existing, existingNames
	report["imported_people"], report["skipped_people"], report["targets"], report["rules"], report["warnings"] = imported, skipped, targets, rules, warnings
	_ = json.NewEncoder(os.Stdout).Encode(report)
	if *verifyOwner != "" {
		u, e := users.FindByUsername(ctx, *verifyOwner)
		if e != nil || u == nil {
			return errors.New("verification user not found")
		}
		return verify(ctx, svc, u.ID, u.Username)
	}
	return nil
}

func verify(ctx context.Context, svc *collector.Service, owner, name string) error {
	rows, e := svc.List(ctx, owner, "target")
	if e != nil {
		return e
	}
	for _, r := range rows {
		var t collector.Target
		if json.Unmarshal(r.Body, &t) != nil || !strings.HasPrefix(t.ID, "legacy-") {
			continue
		}
		result := map[string]any{"username": name, "target": t.Name, "target_id": t.ID, "source": t.Source}
		if t.Config["search_only"] == true {
			_, e = svc.Discover(ctx, t)
			result["search_root"] = true
		} else {
			var run collector.Run
			run, e = svc.Scan(ctx, owner, t.ID, true, nil)
			result["count"], result["read_identity"] = run.Count, run.ReadIdentity
		}
		result["ok"] = e == nil
		if e != nil {
			result["error"] = e.Error()
		}
		_ = json.NewEncoder(os.Stdout).Encode(result)
	}
	return nil
}
