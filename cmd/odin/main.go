// Command odin is Odin: its first argument names a service, or migrate, setup, upgrade or version.
package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/signal"
	"slices"
	"syscall"
	// A time zone is checked by name, and the image may hold none.
	_ "time/tzdata"

	"github.com/iRavenIO/odin/internal/app"
	"github.com/iRavenIO/odin/pkg/logx"
	"github.com/iRavenIO/odin/pkg/version"
)

func run(ctx context.Context, command string, args []string) error {
	switch {
	case command == "config" && len(args) > 0:
		if len(args) != 1 || args[0] != "--new-setup-code" {
			return errors.New("config takes no argument but --new-setup-code")
		}
		logx.Setup(os.Stdout, "odin", os.Getenv("ODIN_LOG_LEVEL") == "debug")
		return app.NewSetupCode(ctx)
	case command == "version":
		_, err := fmt.Println(version.Release)
		return err
	case command == "migrate":
		logx.Setup(os.Stdout, "odin", os.Getenv("ODIN_LOG_LEVEL") == "debug")
		return app.Migrate(ctx)
	case command == "upgrade":
		checked := len(args) == 2 && args[1] == "--old-copies-checked"
		if len(args) != 1 && !checked {
			return errors.New("upgrade takes one step: check, backup, expand, wait, finish or settle, and after it " +
				"--old-copies-checked where the job asks for it")
		}
		logx.Setup(os.Stderr, "odin", os.Getenv("ODIN_LOG_LEVEL") == "debug")
		return app.Upgrade(ctx, args[0], checked)
	case command == "setup":
		if len(args) != 1 {
			return errors.New("setup takes one argument: the file of the installation")
		}
		logx.Setup(os.Stderr, "odin", os.Getenv("ODIN_LOG_LEVEL") == "debug")
		return app.Setup(ctx, args[0])
	case slices.Contains(app.Services, command):
		logx.Setup(os.Stdout, "odin", os.Getenv("ODIN_LOG_LEVEL") == "debug")
		return app.Run(ctx, command)
	}
	return errors.New("the first argument is config, events, mail, migrate, setup, upgrade or version")
}

func main() {
	var command string
	if len(os.Args) > 1 {
		command = os.Args[1]
	}
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGTERM, os.Interrupt)
	err := run(ctx, command, os.Args[min(2, len(os.Args)):])
	stop()
	if err != nil {
		fmt.Fprintln(os.Stderr, "odin:", err)
	}
	os.Exit(app.ExitStatus(err))
}
