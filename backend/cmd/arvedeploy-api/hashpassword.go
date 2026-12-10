package main

import (
	"bufio"
	"errors"
	"fmt"
	"io"
	"strings"

	"github.com/arvedeploy/arvedeploy/internal/crypto"
)

// hashPasswordCommand reads one password line from in and writes its hash in
// the format the API stores (used by "arvedeploy-panel password"). The
// password never appears in process arguments.
func hashPasswordCommand(in io.Reader, out io.Writer) error {
	line, err := bufio.NewReader(in).ReadString('\n')
	if err != nil && !errors.Is(err, io.EOF) {
		return err
	}
	password := strings.TrimRight(line, "\r\n")
	if len(password) < 12 {
		return errors.New("password must be at least 12 characters")
	}
	hash, err := crypto.HashPassword(password)
	if err != nil {
		return err
	}
	_, err = fmt.Fprintln(out, hash)
	return err
}
