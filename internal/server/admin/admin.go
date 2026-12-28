// Package admin выполняет команды администратора непосредственно с базой данных.
package admin

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"
	"text/tabwriter"
	"time"
	"unicode"

	"gophkeeper/internal/server/configure"
	"gophkeeper/internal/server/database"
	"gophkeeper/internal/server/grpcmode"
	"gophkeeper/internal/server/keyfile"
	"gophkeeper/internal/store"

	"golang.org/x/term"
)

// ErrUsage неверная команда или ее аргументы.
var ErrUsage = errors.New("неверная команда")

const maxInputLen = 4096

// console ввод и вывод команды.
type console struct {
	in     *os.File
	reader *bufio.Reader
	out    io.Writer // результат
	prompt io.Writer // приглашения к вводу
}

// Run выполняет команду args.
func Run(ctx context.Context, cfg configure.Config, args []string, in *os.File, out io.Writer, prompt io.Writer) error {
	c := &console{in: in, reader: bufio.NewReader(io.LimitReader(in, maxInputLen)), out: out, prompt: prompt}
	if len(args) == 1 && args[0] == "cert" {
		cert, err := keyfile.Certificate(cfg)
		if err != nil {
			return err
		}
		_, err = fmt.Fprintln(out, keyfile.Fingerprint(cert))
		return err
	}
	if len(args) < 2 || args[0] != "user" {
		return fmt.Errorf("%w: %s", ErrUsage, strings.Join(args, " "))
	}

	command, args := args[1], args[2:]
	yes := false
	if command == "delete" {
		args, yes = cutYes(args)
	}
	wantArgs := 1
	if command == "list" {
		wantArgs = 0
	}
	if len(args) != wantArgs {
		return fmt.Errorf("%w: user %s: неверное число аргументов", ErrUsage, command)
	}
	var run func(db store.StorageInterface) error
	switch command {
	case "add":
		run = func(db store.StorageInterface) error { return c.addUser(ctx, db, args[0]) }
	case "passwd":
		run = func(db store.StorageInterface) error { return c.setPassword(ctx, db, args[0]) }
	case "list":
		run = func(db store.StorageInterface) error { return c.listUsers(ctx, db) }
	case "delete":
		run = func(db store.StorageInterface) error { return c.deleteUser(ctx, db, cfg.WorkPath, args[0], yes) }
	default:
		return fmt.Errorf("%w: user %s", ErrUsage, command)
	}

	db, err := database.Open(ctx, cfg)
	if err != nil {
		return err
	}
	defer db.Close()
	return run(db)
}

func cutYes(args []string) (rest []string, yes bool) {
	for _, arg := range args {
		if arg == "--yes" || arg == "-yes" {
			yes = true
		} else {
			rest = append(rest, arg)
		}
	}
	return rest, yes
}

func (c *console) addUser(ctx context.Context, db store.StorageInterface, login string) error {
	if strings.HasPrefix(login, "-") || !store.ValidLogin(login) {
		return errors.New("логин должен быть от 1 до 255 байт, без управляющих символов и дефиса в начале")
	}
	password, err := c.readNewPassword(ctx)
	if err != nil {
		return err
	}
	_, err = db.UserRegister(ctx, login, password, nil)
	if errors.Is(err, store.ErrLoginDuplicate) {
		return fmt.Errorf("пользователь %s уже существует", login)
	}
	if err != nil {
		return err
	}
	_, err = fmt.Fprintf(c.out, "Пользователь %s добавлен\n", login)
	return err
}

func (c *console) setPassword(ctx context.Context, db store.StorageInterface, login string) error {
	if err := requireUser(ctx, db, login); err != nil {
		return err
	}
	password, err := c.readNewPassword(ctx)
	if err != nil {
		return err
	}
	if err := db.SetPassword(ctx, login, password); err != nil {
		return userError(login, err)
	}
	_, err = fmt.Fprintf(c.out, "Пароль пользователя %s изменен, выданные токены отозваны\n", login)
	return err
}

func (c *console) listUsers(ctx context.Context, db store.StorageInterface) error {
	users, err := db.ListUsers(ctx)
	if err != nil {
		return err
	}
	w := tabwriter.NewWriter(c.out, 0, 0, 2, ' ', 0)
	fmt.Fprintln(w, "ЛОГИН\tЗАПИСЕЙ\tСОЗДАН\tПОСЛЕДНИЙ ВХОД")
	for _, user := range users {
		fmt.Fprintf(w, "%s\t%d\t%s\t%s\n", printable(user.Login), user.Fields,
			user.RegisteredAt.Local().Format(time.DateTime), user.LastTime.Local().Format(time.DateTime))
	}
	return w.Flush()
}

func (c *console) deleteUser(ctx context.Context, db store.StorageInterface, workPath string, login string, yes bool) error {
	if err := requireUser(ctx, db, login); err != nil {
		return err
	}
	if !yes {
		fmt.Fprintf(c.prompt, "Удалить пользователя %s, все его записи и файлы? Введите yes: ", printable(login))
		answer, err := c.readLine(ctx)
		if err != nil {
			return err
		}
		if answer != "yes" {
			return errors.New("удаление отменено")
		}
	}
	err := db.DeleteUser(ctx, login, func(id string) error { return grpcmode.RemoveFile(workPath, id) })
	if err != nil {
		return userError(login, err)
	}
	_, err = fmt.Fprintf(c.out, "Пользователь %s удален\n", printable(login))
	return err
}

// requireUser проверяет логин до вопросов администратору.
func requireUser(ctx context.Context, db store.StorageInterface, login string) error {
	_, err := db.ListFields(ctx, login)
	return userError(login, err)
}

func userError(login string, err error) error {
	if errors.Is(err, store.ErrUserNotFound) {
		return fmt.Errorf("пользователь %s не найден", printable(login))
	}
	return err
}

// printable заменяет непечатаемые символы, чтобы логин не управлял терминалом.
func printable(s string) string {
	return strings.Map(func(r rune) rune {
		if unicode.IsPrint(r) {
			return r
		}
		return '?'
	}, s)
}

func (c *console) readNewPassword(ctx context.Context) (string, error) {
	var password string
	var err error
	if term.IsTerminal(int(c.in.Fd())) {
		password, err = c.readHidden(ctx, "Пароль: ")
		if err != nil {
			return "", err
		}
		repeat, err := c.readHidden(ctx, "Повторите пароль: ")
		if err != nil {
			return "", err
		}
		if repeat != password {
			return "", errors.New("пароли не совпадают")
		}
	} else {
		password, err = c.readLine(ctx)
		if err != nil {
			return "", err
		}
	}
	if !store.ValidPassword(password) {
		return "", errors.New("пароль должен быть от 1 до 72 байт")
	}
	return password, nil
}

// readHidden читает строку с терминала без отображения.
func (c *console) readHidden(ctx context.Context, prompt string) (string, error) {
	fd := int(c.in.Fd())
	state, err := term.GetState(fd)
	if err != nil {
		return "", err
	}
	fmt.Fprint(c.prompt, prompt)
	defer fmt.Fprintln(c.prompt)
	password, err := wait(ctx, func() (string, error) {
		data, err := term.ReadPassword(fd)
		return string(data), err
	})
	if ctx.Err() != nil {
		// Чтение прервано сигналом, без этого терминал остался бы без отображения.
		_ = term.Restore(fd, state)
	}
	return password, err
}

// readLine читает строку, последняя может быть без перевода строки.
func (c *console) readLine(ctx context.Context) (string, error) {
	return wait(ctx, func() (string, error) {
		line, err := c.reader.ReadString('\n')
		if err != nil && (!errors.Is(err, io.EOF) || line == "") {
			return "", fmt.Errorf("чтение ввода: %w", err)
		}
		return strings.TrimRight(line, "\r\n"), nil
	})
}

// wait прерывает ожидание ввода при отмене ctx. Само чтение прервать нельзя, оно
// заканчивается вместе с процессом.
func wait(ctx context.Context, read func() (string, error)) (string, error) {
	type result struct {
		text string
		err  error
	}
	done := make(chan result, 1)
	go func() {
		text, err := read()
		done <- result{text, err}
	}()
	select {
	case r := <-done:
		return r.text, r.err
	case <-ctx.Done():
		return "", errors.New("прервано")
	}
}
