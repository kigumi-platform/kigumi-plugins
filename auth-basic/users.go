package main

import (
	"bufio"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"strings"
	"text/tabwriter"
	"time"

	"golang.org/x/crypto/bcrypt"
	"golang.org/x/term"
)

const (
	defaultBcryptCost = 12
	minPasswordLen    = 8
)

// bcryptCost is a variable only so tests can lower it.
var bcryptCost = defaultBcryptCost

const usersUsage = `usage: auth-basic users <command> [--data-dir DIR]

commands:
  add <username> [--groups a,b]   add a user (prompts for the password)
  passwd <username>               replace a user's password
  groups <username> a,b           replace groups (empty string clears)
  remove <username>               remove a user
  list                            list users (never shows hashes)

--data-dir defaults to $KIGUMI_DATA_DIR.
`

// runUsers runs the `users` subcommands and returns the process exit code.
func runUsers(args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	if err := usersMain(args, stdin, stdout, stderr); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		fmt.Fprintf(stderr, "auth-basic: %v\n", err)
		return 1
	}
	return 0
}

func usersMain(args []string, stdin io.Reader, stdout, stderr io.Writer) error {
	if len(args) == 0 {
		return errors.New(strings.TrimSpace(usersUsage))
	}
	cmd, rest := args[0], args[1:]
	if cmd == "-h" || cmd == "--help" || cmd == "help" {
		fmt.Fprint(stdout, usersUsage)
		return nil
	}

	fs := flag.NewFlagSet("users "+cmd, flag.ContinueOnError)
	fs.SetOutput(stderr)
	dataDir := fs.String("data-dir", os.Getenv("KIGUMI_DATA_DIR"), "data directory (default $KIGUMI_DATA_DIR)")
	var groups *string
	var wantPos int
	switch cmd {
	case "add":
		groups = fs.String("groups", "", "comma-separated groups")
		wantPos = 1
	case "passwd", "remove":
		wantPos = 1
	case "groups":
		wantPos = 2
	case "list":
	default:
		return fmt.Errorf("unknown users command %q\n%s", cmd, strings.TrimSpace(usersUsage))
	}
	pos, err := parseInterspersed(fs, rest)
	if err != nil {
		return err
	}
	if len(pos) != wantPos {
		return fmt.Errorf("usage: %s", cmdUsage(cmd))
	}
	if *dataDir == "" {
		return errors.New("no data directory: pass --data-dir or set KIGUMI_DATA_DIR")
	}
	dir := *dataDir

	switch cmd {
	case "list":
		return listUsers(dir, stdout)
	case "groups":
		name, err := normalizeUsername(pos[0])
		if err != nil {
			return err
		}
		g, err := parseGroups(pos[1])
		if err != nil {
			return err
		}
		return updateUsers(dir, func(f *userFile) error {
			i := findUser(f, name)
			if i < 0 {
				return fmt.Errorf("user %q not found", name)
			}
			f.Users[i].Groups = g
			return nil
		})
	case "remove":
		name, err := normalizeUsername(pos[0])
		if err != nil {
			return err
		}
		if err := updateUsers(dir, func(f *userFile) error {
			i := findUser(f, name)
			if i < 0 {
				return fmt.Errorf("user %q not found", name)
			}
			f.Users = append(f.Users[:i], f.Users[i+1:]...)
			return nil
		}); err != nil {
			return err
		}
		fmt.Fprintf(stdout, "removed user %s\n", name)
		return nil
	}

	// add and passwd: validate, then prompt for the password, then write.
	name, err := normalizeUsername(pos[0])
	if err != nil {
		return err
	}
	var g []string
	if cmd == "add" {
		if g, err = parseGroups(*groups); err != nil {
			return err
		}
	}
	// Fail early on an existing/missing user before prompting.
	existing, err := readUsers(dir)
	if err != nil {
		return err
	}
	exists := findUser(existing, name) >= 0
	if cmd == "add" && exists {
		return fmt.Errorf("user %q already exists", name)
	}
	if cmd == "passwd" && !exists {
		return fmt.Errorf("user %q not found", name)
	}
	pw, err := newPrompter(stdin, stderr).password()
	if err != nil {
		return err
	}
	hash, err := bcrypt.GenerateFromPassword([]byte(pw), bcryptCost)
	if err != nil {
		return err
	}
	if cmd == "add" {
		err = updateUsers(dir, func(f *userFile) error {
			if findUser(f, name) >= 0 {
				return fmt.Errorf("user %q already exists", name)
			}
			f.Users = append(f.Users, User{Username: name, PasswordHash: string(hash), Groups: g, CreatedAt: time.Now().UTC().Truncate(time.Second)})
			return nil
		})
		if err == nil {
			fmt.Fprintf(stdout, "added user %s\n", name)
		}
		return err
	}
	err = updateUsers(dir, func(f *userFile) error {
		i := findUser(f, name)
		if i < 0 {
			return fmt.Errorf("user %q not found", name)
		}
		f.Users[i].PasswordHash = string(hash)
		return nil
	})
	if err == nil {
		fmt.Fprintf(stdout, "updated password for %s\n", name)
	}
	return err
}

func cmdUsage(cmd string) string {
	switch cmd {
	case "add":
		return "auth-basic users add <username> [--groups a,b] [--data-dir DIR]"
	case "groups":
		return "auth-basic users groups <username> a,b [--data-dir DIR]"
	case "list":
		return "auth-basic users list [--data-dir DIR]"
	}
	return "auth-basic users " + cmd + " <username> [--data-dir DIR]"
}

func findUser(f *userFile, name string) int {
	for i, u := range f.Users {
		if u.Username == name {
			return i
		}
	}
	return -1
}

func listUsers(dir string, out io.Writer) error {
	f, err := readUsers(dir)
	if err != nil {
		return err
	}
	tw := tabwriter.NewWriter(out, 0, 4, 2, ' ', 0)
	fmt.Fprintln(tw, "USERNAME\tGROUPS\tCREATED")
	for _, u := range f.Users {
		fmt.Fprintf(tw, "%s\t%s\t%s\n", u.Username, strings.Join(u.Groups, ","), u.CreatedAt.Format(time.RFC3339))
	}
	return tw.Flush()
}

// parseInterspersed parses flags that may appear before or after positional arguments.
func parseInterspersed(fs *flag.FlagSet, args []string) ([]string, error) {
	var pos []string
	for {
		if err := fs.Parse(args); err != nil {
			return nil, err
		}
		args = fs.Args()
		if len(args) == 0 {
			return pos, nil
		}
		pos = append(pos, args[0])
		args = args[1:]
	}
}

// prompter reads the new password: from the terminal without echo, or from
// stdin lines when stdin is not a terminal (twice, which must match).
type prompter struct {
	in  io.Reader
	out io.Writer
	br  *bufio.Reader
}

func newPrompter(in io.Reader, out io.Writer) *prompter {
	return &prompter{in: in, out: out, br: bufio.NewReader(in)}
}

func (p *prompter) readSecret(prompt string) (string, error) {
	if f, ok := p.in.(*os.File); ok && term.IsTerminal(int(f.Fd())) {
		fmt.Fprint(p.out, prompt)
		b, err := term.ReadPassword(int(f.Fd()))
		fmt.Fprintln(p.out)
		return string(b), err
	}
	line, err := p.br.ReadString('\n')
	if err != nil && (!errors.Is(err, io.EOF) || line == "") {
		return "", errors.New("no password provided on stdin")
	}
	return strings.TrimRight(line, "\r\n"), nil
}

func (p *prompter) password() (string, error) {
	pw, err := p.readSecret("Password: ")
	if err != nil {
		return "", err
	}
	if len(pw) < minPasswordLen {
		return "", fmt.Errorf("password must be at least %d characters", minPasswordLen)
	}
	again, err := p.readSecret("Repeat password: ")
	if err != nil {
		return "", err
	}
	if pw != again {
		return "", errors.New("passwords do not match")
	}
	return pw, nil
}
