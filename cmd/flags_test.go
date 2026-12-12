package cmd

import (
	"fmt"
	"testing"

	"github.com/spf13/cobra"
)

// initFlagsLikeExecute runs the flag setup cobra performs when a command is
// executed — adding the default --help/-h and --version flags and merging the
// persistent flags of its parents — and returns the panic, if any, as an
// error. pflag panics when two flags in one set claim the same name or
// shorthand, but only here: registering the flags in init() succeeds, so a
// clash compiles, builds and passes every test that never runs the command.
func initFlagsLikeExecute(c *cobra.Command) (err error) {
	defer func() {
		if r := recover(); r != nil {
			err = fmt.Errorf("%v", r)
		}
	}()
	c.InitDefaultHelpFlag()
	c.InitDefaultVersionFlag()
	c.LocalFlags()     // merges the parents' persistent flags in
	c.InheritedFlags() // and the other direction
	return nil
}

// Every command in the tree must survive the flag setup cobra does at execute
// time. `sr split` once gave --by-hunk the shorthand -h, which collides with
// --help's and made every invocation of the command panic, `--help` included.
func TestCommandTree_NoFlagClashes(t *testing.T) {
	var walk func(c *cobra.Command)
	walk = func(c *cobra.Command) {
		if err := initFlagsLikeExecute(c); err != nil {
			t.Errorf("%q: %v", c.CommandPath(), err)
		}
		for _, sub := range c.Commands() {
			walk(sub)
		}
	}
	walk(rootCmd)
}
