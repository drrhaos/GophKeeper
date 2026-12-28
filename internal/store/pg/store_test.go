// Package pg реализует взаимодействие с базой данной Postgres.
package pg

import (
	"context"
	"errors"
	"fmt"
	"os"
	"reflect"
	"strings"
	"testing"
	"time"

	"gophkeeper/internal/server/configure"
	"gophkeeper/internal/store"
	"gophkeeper/pkg/proto"

	"github.com/golang-migrate/migrate/v4"
	"github.com/golang-migrate/migrate/v4/source/iofs"
	"github.com/jackc/pgx/v5"
	"github.com/testcontainers/testcontainers-go"
	"github.com/testcontainers/testcontainers-go/modules/postgres"
	"github.com/testcontainers/testcontainers-go/wait"
)

const (
	testUser     = "usr"
	testPassword = "pass"
)

// containerDSN адрес общего для пакета контейнера, %s заменяется именем базы.
var containerDSN string

func TestMain(m *testing.M) {
	os.Exit(runTests(m))
}

func runTests(m *testing.M) int {
	ctx := context.Background()
	container, err := postgres.Run(ctx,
		"docker.io/postgres:16-alpine",
		postgres.WithDatabase("postgres"),
		postgres.WithUsername(testUser),
		postgres.WithPassword(testPassword),
		testcontainers.WithWaitStrategy(
			wait.ForLog("database system is ready to accept connections").
				WithOccurrence(2).
				WithStartupTimeout(30*time.Second)),
	)
	if err != nil {
		fmt.Printf("failed to start container: %s\n", err)
		return 1
	}
	defer func() {
		if err := container.Terminate(ctx); err != nil {
			fmt.Printf("failed to terminate container: %s\n", err)
		}
	}()

	host, err := container.Host(ctx)
	if err != nil {
		fmt.Println(err)
		return 1
	}
	port, err := container.MappedPort(ctx, "5432")
	if err != nil {
		fmt.Println(err)
		return 1
	}
	containerDSN = fmt.Sprintf("postgres://%s:%s@%s:%s/", testUser, testPassword, host, port.Port()) + "%s?sslmode=disable"
	return m.Run()
}

// newEmptyDB создает для теста отдельную базу без миграций и возвращает ее DSN.
func newEmptyDB(t *testing.T) string {
	t.Helper()
	ctx := context.Background()
	admin, err := pgx.Connect(ctx, fmt.Sprintf(containerDSN, "postgres"))
	if err != nil {
		t.Fatal(err)
	}
	defer admin.Close(ctx)

	name := strings.ToLower(t.Name())
	if _, err := admin.Exec(ctx, "CREATE DATABASE "+pgx.Identifier{name}.Sanitize()); err != nil {
		t.Fatal(err)
	}
	return fmt.Sprintf(containerDSN, name)
}

func newTestDB(t *testing.T) *Database {
	t.Helper()
	dsn := newEmptyDB(t)
	if err := Migrations(configure.Config{DatabaseDsn: dsn}); err != nil {
		t.Fatal(err)
	}
	db := NewDatabase(dsn)
	if db == nil {
		t.Fatal("failed to connect")
	}
	t.Cleanup(db.Conn.Close)
	return db
}

// Обновление базы версии 1 с данными не должно терять записи.
func TestMigrations_Upgrade(t *testing.T) {
	ctx := context.Background()
	dsn := newEmptyDB(t)
	source, err := iofs.New(fs, "migrations")
	if err != nil {
		t.Fatal(err)
	}
	m, err := migrate.NewWithSourceInstance("iofs", source, dsn)
	if err != nil {
		t.Fatal(err)
	}
	if err := m.Migrate(1); err != nil {
		t.Fatal(err)
	}
	db := NewDatabase(dsn)
	defer db.Conn.Close()
	if err := db.UserRegister(ctx, "test", "test"); err != nil {
		t.Fatal(err)
	}
	_, err = db.Conn.Exec(ctx, `INSERT INTO store (user_id, uuid, login, password, data, card_number, card_cvc, card_date, card_owner, file_name, update_at)
		SELECT id, 'old', 'l', 'p', '', '', '', '', '', '', now() FROM users`)
	if err != nil {
		t.Fatal(err)
	}

	if err := Migrations(configure.Config{DatabaseDsn: dsn}); err != nil {
		t.Fatal(err)
	}
	list, ok := db.ListFields(ctx, "test")
	if !ok || list.GetData()["old"].GetPassword() != "p" {
		t.Errorf("record lost after upgrade: %v", list)
	}
}

func TestDatabase_Name(t *testing.T) {
	ctx := context.Background()
	db := newTestDB(t)
	if err := db.UserRegister(ctx, "test", "test"); err != nil {
		t.Fatal(err)
	}
	id, _, _ := db.AddField(ctx, "test", &proto.FieldKeep{Name: "first"})
	list, _ := db.ListFields(ctx, "test")
	if got := list.GetData()[id].GetName(); got != "first" {
		t.Errorf("name after add = %q", got)
	}
	db.EditField(ctx, "test", id, &proto.FieldKeep{Name: "second"})
	list, _ = db.ListFields(ctx, "test")
	if got := list.GetData()[id].GetName(); got != "second" {
		t.Errorf("name after edit = %q", got)
	}
}

func TestDatabase_MissingRows(t *testing.T) {
	ctx := context.Background()
	db := newTestDB(t)
	for _, user := range []string{"owner", "other"} {
		if err := db.UserRegister(ctx, user, "test"); err != nil {
			t.Fatal(err)
		}
	}
	id, _, _ := db.AddField(ctx, "owner", &proto.FieldKeep{})

	if !db.HasField(ctx, "owner", id) || db.HasField(ctx, "other", id) || db.HasField(ctx, "owner", "missing") {
		t.Error("HasField does not respect the owner")
	}
	if _, ok := db.EditField(ctx, "other", id, &proto.FieldKeep{}); ok {
		t.Error("edited a record of another user")
	}
	if _, ok := db.DelField(ctx, "other", id); ok {
		t.Error("deleted a record of another user")
	}
	if err := db.UserLogin(ctx, "missing", "test"); !errors.Is(err, store.ErrAuthentication) {
		t.Errorf("unknown user: %v", err)
	}
}

func TestDatabase_ConcurrentRegister(t *testing.T) {
	db := newTestDB(t)
	const attempts = 4
	errs := make(chan error, attempts)
	for i := 0; i < attempts; i++ {
		go func() { errs <- db.UserRegister(context.Background(), "same", "test") }()
	}
	created := 0
	for i := 0; i < attempts; i++ {
		switch err := <-errs; {
		case err == nil:
			created++
		case !errors.Is(err, store.ErrLoginDuplicate):
			t.Errorf("unexpected error: %v", err)
		}
	}
	if created != 1 {
		t.Errorf("created %d users", created)
	}
}

func TestDatabase_ListFields(t *testing.T) {
	db := newTestDB(t)

	err := db.UserRegister(context.Background(), "test", "test")
	if err != nil {
		t.Error(err)
	}

	db.AddField(context.Background(), "test", &proto.FieldKeep{
		Login:    "test",
		Password: "test2",
	})
	db.AddField(context.Background(), "test", &proto.FieldKeep{
		Login:    "test3",
		Password: "test2",
	})

	type args struct {
		ctx  context.Context
		user string
	}
	tests := []struct {
		name   string
		args   args
		wantOk bool
	}{
		{
			name: "Positive test #1",
			args: args{
				ctx:  context.Background(),
				user: "test",
			},
			wantOk: true,
		},
		{
			name: "Negative test #1",
			args: args{
				ctx:  context.Background(),
				user: "test2",
			},
			wantOk: false,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, gotOk := db.ListFields(tt.args.ctx, tt.args.user)

			if gotOk != tt.wantOk {
				t.Errorf("Database.ListFields() gotOk = %v, want %v", gotOk, tt.wantOk)
			}
		})
	}
}

func TestDatabase_UserRegister(t *testing.T) {
	db := newTestDB(t)

	type args struct {
		ctx      context.Context
		login    string
		password string
	}
	tests := []struct {
		name    string
		args    args
		wantErr bool
	}{
		{
			name: "Positive test #1",
			args: args{
				ctx:      context.Background(),
				login:    "test",
				password: "test",
			},
			wantErr: false,
		},
		{
			name: "Negative test #1",
			args: args{
				ctx:      context.Background(),
				login:    "test",
				password: "test",
			},
			wantErr: true,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if err := db.UserRegister(tt.args.ctx, tt.args.login, tt.args.password); (err != nil) != tt.wantErr {
				t.Errorf("Database.UserRegister() error = %v, wantErr %v", err, tt.wantErr)
			}
		})
	}
}

func TestDatabase_UserLogin(t *testing.T) {
	db := newTestDB(t)

	err := db.UserRegister(context.Background(), "test", "test")
	if err != nil {
		t.Error(err)
	}

	type args struct {
		ctx      context.Context
		login    string
		password string
	}
	tests := []struct {
		name    string
		args    args
		wantErr bool
	}{
		{
			name: "Positive test #1",
			args: args{
				ctx:      context.Background(),
				login:    "test",
				password: "test",
			},
			wantErr: false,
		},
		{
			name: "Negative test #1",
			args: args{
				ctx:      context.Background(),
				login:    "test",
				password: "test2",
			},
			wantErr: true,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if err := db.UserLogin(tt.args.ctx, tt.args.login, tt.args.password); (err != nil) != tt.wantErr {
				t.Errorf("Database.UserLogin() error = %v, wantErr %v", err, tt.wantErr)
			}
		})
	}
}

func TestDatabase_AddField(t *testing.T) {
	db := newTestDB(t)

	err := db.UserRegister(context.Background(), "test", "test")
	if err != nil {
		t.Error(err)
	}

	type args struct {
		ctx  context.Context
		user string
		data *proto.FieldKeep
	}
	tests := []struct {
		name  string
		args  args
		want  string
		want1 *proto.FieldKeep
		want2 bool
	}{
		{
			name: "Positive test #1",
			args: args{
				ctx:  context.Background(),
				user: "test",
				data: &proto.FieldKeep{
					Login:    "test",
					Password: "test",
				},
			},
			want: "66323904-cbbc-46cf-bc3b-bd84362c426a",
			want1: &proto.FieldKeep{
				Login:    "test",
				Password: "test",
			},
			want2: true,
		},
		{
			name: "Negative test #1",
			args: args{
				ctx:  context.Background(),
				user: "test2",
				data: &proto.FieldKeep{
					Login:    "test",
					Password: "test",
				},
			},
			want:  "",
			want1: nil,
			want2: false,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, got1, got2 := db.AddField(tt.args.ctx, tt.args.user, tt.args.data)
			if got2 != tt.want2 {
				t.Errorf("Database.AddField() got2 = %v, want %v", got2, tt.want2)
			}
			if len([]rune(got)) != len([]rune(tt.want)) {
				t.Errorf("Database.AddField() got = %v", got)
			}
			if !reflect.DeepEqual(got1, tt.want1) {
				t.Errorf("Database.AddField() got1 = %v, want %v", got1, tt.want1)
			}
		})
	}
}

func TestDatabase_EditField(t *testing.T) {
	db := newTestDB(t)

	err := db.UserRegister(context.Background(), "test", "test")
	if err != nil {
		t.Error(err)
	}

	uuid1, _, _ := db.AddField(context.Background(), "test", &proto.FieldKeep{
		Login:    "test",
		Password: "test2",
	})
	uuid2, _, _ := db.AddField(context.Background(), "test", &proto.FieldKeep{
		Login:    "test3",
		Password: "test2",
	})

	type args struct {
		ctx  context.Context
		user string
		uuid string
		data *proto.FieldKeep
	}
	tests := []struct {
		name  string
		args  args
		want  *proto.FieldKeep
		want1 bool
	}{
		{
			name: "Positive test #1",
			args: args{
				ctx:  context.Background(),
				user: "test",
				uuid: uuid1,
				data: &proto.FieldKeep{
					Login:    "test2",
					Password: "test2",
				},
			},
			want: &proto.FieldKeep{
				Login:    "test2",
				Password: "test2",
			},
			want1: true,
		},
		{
			name: "Negative test #1",
			args: args{
				ctx:  context.Background(),
				user: "test2",
				uuid: uuid2,
				data: &proto.FieldKeep{
					Login:    "test3",
					Password: "test3",
				},
			},
			want:  nil,
			want1: false,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, got1 := db.EditField(tt.args.ctx, tt.args.user, tt.args.uuid, tt.args.data)
			if !reflect.DeepEqual(got, tt.want) {
				t.Errorf("Database.EditField() got = %v, want %v", got, tt.want)
			}
			if got1 != tt.want1 {
				t.Errorf("Database.EditField() got1 = %v, want %v", got1, tt.want1)
			}
		})
	}
}

func TestDatabase_getUserID(t *testing.T) {
	db := newTestDB(t)

	err := db.UserRegister(context.Background(), "test", "test")
	if err != nil {
		t.Error(err)
	}

	type args struct {
		ctx  context.Context
		user string
	}
	tests := []struct {
		name    string
		args    args
		wantErr bool
	}{
		{
			name: "Positive test #1",
			args: args{
				ctx:  context.Background(),
				user: "test",
			},
			wantErr: false,
		},
		{
			name: "Negative test #1",
			args: args{
				ctx:  context.Background(),
				user: "test2",
			},
			wantErr: true,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := db.getUserID(tt.args.ctx, tt.args.user)
			if (err != nil) != tt.wantErr {
				t.Errorf("Database.getUserID() error = %v, wantErr %v", err, tt.wantErr)
				return
			}
		})
	}
}

func TestDatabase_DelField(t *testing.T) {
	db := newTestDB(t)

	err := db.UserRegister(context.Background(), "test", "test")
	if err != nil {
		t.Error(err)
	}

	uuid1, _, _ := db.AddField(context.Background(), "test", &proto.FieldKeep{
		Login:    "test",
		Password: "test2",
	})
	uuid2, _, _ := db.AddField(context.Background(), "test", &proto.FieldKeep{
		Login:    "test3",
		Password: "test2",
	})

	type args struct {
		ctx  context.Context
		user string
		uuid string
	}
	tests := []struct {
		name  string
		args  args
		want  string
		want1 bool
	}{
		{
			name: "Positive test #1",
			args: args{
				ctx:  context.Background(),
				user: "test",
				uuid: uuid1,
			},
			want:  uuid1,
			want1: true,
		},
		{
			name: "Negative test #1",
			args: args{
				ctx:  context.Background(),
				user: "test2",
				uuid: uuid2,
			},
			want1: false,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, got1 := db.DelField(tt.args.ctx, tt.args.user, tt.args.uuid)
			if got != tt.want {
				t.Errorf("Database.DelField() got = %v, want %v", got, tt.want)
			}
			if got1 != tt.want1 {
				t.Errorf("Database.DelField() got1 = %v, want %v", got1, tt.want1)
			}
		})
	}
}
