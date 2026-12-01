// Package host is the ready-to-run entry point of any host program built on
// SemReg. A program that imports this package and the driver factories it
// chooses is a complete host: one call plans and starts the instances, waits for
// their first publications, hands the program a Site from which it captures the
// whole installation, walks every node, value and method, runs an operation and
// waits for its outcome, and closes everything at the end. The package imports
// no concrete driver.
//
// A host program:
//
//	package main
//
//	import (
//		"context"
//		"os"
//
//		"github.com/Project-Helianthus/helianthus-semreg/semreg/host"
//		"example.org/mydriver"
//	)
//
//	func main() {
//		os.Exit(host.Main(os.Args, run, mydriver.Factory{}))
//	}
//
//	func run(ctx context.Context, site *host.Site, task host.Task) error {
//		cut, err := site.Cut(ctx)
//		if err != nil {
//			return err
//		}
//		defer cut.Close()
//		if _, err := cut.Walk(ctx, host.AllVisible(100), func(host.WalkEntry) error { return nil }); err != nil {
//			return err
//		}
//		if task.Selection == nil {
//			return nil
//		}
//		prepared, err := cut.Prepare(ctx, *task.Selection)
//		if err != nil {
//			return err
//		}
//		receipt, err := site.Invoke(ctx, prepared)
//		if err != nil {
//			return err
//		}
//		_, err = site.WaitOutcome(ctx, receipt.ID)
//		return err
//	}
//
// Main takes the positional inputs `<program> [installation.json
// [selection.json|-]]`. A host that parses its own flags calls DispatchEarly
// first and then Open.
//
// The session passed to a managed driver's Start implements
// driver.ResourceIdentitySession. Use its scope to fill the
// installation, driver and instance of each NodeKey and the bridge of each
// NodeRef. The identity port satisfies an allocator that accepts a
// NodeKey and returns a resource ID. An exact key for a planned transport link
// resolves to the installation's existing link. New keys are recorded in the
// installation identity checkpoint and survive reopening the same state
// directory. Configured parent anchors must name a resource already allocated
// in the same scope. The driver publishes resources separately through the
// session publisher and propagates allocation errors to its caller.
package host
