package main

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/signal"
	"strconv"
	"strings"
	"time"

	"github.com/arvedeploy/arvedeploy/internal/cloudflare"
)

const cloudflareUsage = "usage: cloudflare add STATE HOST PORT [--open PATH/*]... [--email EMAIL] [--yes] | remove STATE HOST [--yes] | list STATE | lookup HOST | token-url"

// cloudflareCommand is the root-only half of "arvedeploy cloudflare". The API
// token comes on stdin, never as an argument, and is not written anywhere.
func cloudflareCommand(args []string, stdin io.Reader, stdout io.Writer) error {
	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt)
	defer cancel()
	ctx, stop := context.WithTimeout(ctx, 10*time.Minute)
	defer stop()
	switch {
	case len(args) == 1 && args[0] == "token-url":
		fmt.Fprintln(stdout, cloudflare.TokenURL())
		return nil
	case len(args) == 2 && args[0] == "lookup":
		fmt.Fprintln(stdout, cloudflare.Lookup(ctx, args[1]))
		return nil
	case len(args) == 2 && args[0] == "list":
		state, err := cloudflare.LoadState(args[1])
		if err != nil {
			return err
		}
		for _, host := range state.Names() {
			fmt.Fprintln(stdout, host)
		}
		return nil
	case len(args) >= 3 && (args[0] == "add" || args[0] == "remove"):
	default:
		return errors.New(cloudflareUsage)
	}

	o := cloudflare.Options{Host: args[2], Proc: "/proc", Out: stdout, Ask: askTerminal}
	rest := args[3:]
	if args[0] == "add" {
		if len(rest) == 0 {
			return errors.New(cloudflareUsage)
		}
		port, err := strconv.Atoi(rest[0])
		if err != nil {
			return errors.New(cloudflareUsage)
		}
		o.Port, rest = port, rest[1:]
	}
	for len(rest) > 0 {
		switch {
		case rest[0] == "--yes":
			o.Yes, rest = true, rest[1:]
		case args[0] == "add" && rest[0] == "--email" && len(rest) > 1:
			o.Email, rest = rest[1], rest[2:]
		case args[0] == "add" && rest[0] == "--open" && len(rest) > 1:
			o.Open, rest = append(o.Open, rest[1]), rest[2:]
		default:
			return errors.New(cloudflareUsage)
		}
	}
	state, err := cloudflare.LoadState(args[1])
	if err != nil {
		return err
	}
	token, err := io.ReadAll(io.LimitReader(stdin, 4<<10))
	if err != nil {
		return err
	}
	client, err := cloudflare.NewClient(os.Getenv("ARVEDEPLOY_CLOUDFLARE_API_URL"), string(token))
	if err != nil {
		return err
	}
	if args[0] == "remove" {
		return cloudflare.Remove(ctx, client, state, o)
	}
	return cloudflare.Add(ctx, client, state, o)
}

// askTerminal talks to the person directly, since stdin carries the token.
func askTerminal(prompt string) (string, error) {
	tty, err := os.OpenFile("/dev/tty", os.O_RDWR, 0)
	if err != nil {
		return "", errors.New("tidak ada terminal untuk bertanya; pakai --email dan --yes")
	}
	defer tty.Close()
	fmt.Fprint(tty, prompt+": ")
	answer, err := bufio.NewReader(tty).ReadString('\n')
	if err != nil && answer == "" {
		return "", err
	}
	return strings.TrimSpace(answer), nil
}
