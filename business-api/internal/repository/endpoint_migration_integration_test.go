package repository

import (
	"context"
	"errors"
	"os"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"

	"inv-api-server/internal/model"
)

func TestEndpointMigrationDatabase(t *testing.T) {
	dsn := os.Getenv("ENDPOINT_MIGRATION_TEST_DATABASE")
	if dsn == "" {
		t.Skip("set ENDPOINT_MIGRATION_TEST_DATABASE to an isolated migration database")
	}
	ctx := context.Background()
	db, err := pgxpool.New(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	repo := NewEndpointMigrationRepository(db)
	const sn = "MB00001122334455"
	panel := model.EndpointMigrationInput{Scope: "panel", MQTTHost: "mqtt.my123.fun", MQTTPort: 8883, Targets: []string{sn}}
	first, err := repo.Create(ctx, panel, 1)
	if err != nil {
		t.Fatal(err)
	}
	missing := panel
	missing.Targets = []string{"MB00001122334456"}
	if _, err := repo.Create(ctx, missing, 1); !errors.Is(err, ErrEndpointMigrationTargets) {
		t.Fatalf("missing SN: %v", err)
	}
	app, err := repo.Create(ctx, model.EndpointMigrationInput{
		Scope: "app", APIBaseURL: "https://api.my123.fun/api/v1", PublishApp: true, AppPercent: 5,
	}, 1)
	if err != nil {
		t.Fatal(err)
	}
	if app.Revision <= first.Revision {
		t.Fatal("expected monotonically increasing revision")
	}
	latest, err := repo.Latest(ctx, "panel", sn)
	if err != nil || latest.Revision != first.Revision {
		t.Fatalf("panel latest: %+v %v", latest, err)
	}
	latest, err = repo.Latest(ctx, "app", "")
	if err != nil || latest.Revision != app.Revision || latest.AppPercent != 5 {
		t.Fatalf("app latest: %+v %v", latest, err)
	}
	paused, err := repo.Pause(ctx, first.Revision, 1)
	if err != nil || paused.PausedAt == nil {
		t.Fatalf("pause: %+v %v", paused, err)
	}
	list, err := repo.List(ctx)
	if err != nil {
		t.Fatal(err)
	}
	for _, row := range list {
		if row.Revision == first.Revision && len(row.Targets) == 1 && row.Targets[0].Status == "pending" {
			return
		}
	}
	t.Fatal("panel and pending target missing in migration list")
}
