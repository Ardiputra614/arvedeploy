package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strconv"

	"github.com/arvedeploy/arvedeploy/internal/files"
)

// filesBase is where the runtime helper keeps per-project data.
const filesBase = "/var/lib/arvedeploy/apps"

// Exit codes understood by the API (internal/api/files.go).
const (
	filesExitOther    = 1
	filesExitNotFound = 2
	filesExitInvalid  = 3
	filesExitNoData   = 4
	filesExitTooLarge = 5
	filesExitExists   = 6
	filesExitNotFile  = 7
	// filesExitIncomplete: the upload was shorter than announced.
	filesExitIncomplete = 8
)

// filesCommand is "arvedeploy-api files OP KEY [PATH [PATH2]]", run as root
// through sudo by the API for the dashboard file manager. It only touches
// /var/lib/arvedeploy/apps/KEY and never follows symlinks.
func filesCommand(args []string, in io.Reader, out io.Writer) (int, error) {
	if len(args) < 2 {
		return filesExitInvalid, errors.New("usage: files list|read|write|mkdir|delete|rename KEY [PATH [PATH2]]")
	}
	op, key, rest := args[0], args[1], args[2:]
	root, err := files.ForProject(filesBase, key)
	if err != nil {
		return filesExitCode(err), err
	}
	arg := func(i int) string {
		if i < len(rest) {
			return rest[i]
		}
		return ""
	}
	switch op {
	case "list":
		var list []files.Entry
		if list, err = root.List(arg(0)); err == nil {
			err = json.NewEncoder(out).Encode(list)
		}
	case "read":
		err = root.Read(arg(0), out)
	case "write":
		size := int64(-1)
		if arg(1) != "" {
			if size, err = strconv.ParseInt(arg(1), 10, 64); err != nil || size < 0 {
				return filesExitInvalid, errors.New("invalid size")
			}
		}
		err = root.Write(arg(0), in, size)
	case "mkdir":
		err = root.Mkdir(arg(0))
	case "delete":
		err = root.Delete(arg(0))
	case "rename":
		err = root.Rename(arg(0), arg(1))
	default:
		err = fmt.Errorf("unknown operation %q", op)
		return filesExitInvalid, err
	}
	if err != nil {
		return filesExitCode(err), err
	}
	return 0, nil
}

func filesExitCode(err error) int {
	switch {
	case errors.Is(err, files.ErrNotFound):
		return filesExitNotFound
	case errors.Is(err, files.ErrInvalidPath):
		return filesExitInvalid
	case errors.Is(err, files.ErrNoData):
		return filesExitNoData
	case errors.Is(err, files.ErrTooLarge):
		return filesExitTooLarge
	case errors.Is(err, files.ErrExists):
		return filesExitExists
	case errors.Is(err, files.ErrNotRegular):
		return filesExitNotFile
	case errors.Is(err, files.ErrIncomplete):
		return filesExitIncomplete
	}
	return filesExitOther
}
