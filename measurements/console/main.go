// Command umc-console is the management console of the UMC demo (measurements/demo.sh).
//
//	umc-console expect --pcfcfg <path> [--dnn internet --sst 1 --sd 010203]
//
// prints the Session-AMBR QER changes the demo waits for, one "<label> <ul_kbps> <dl_kbps>" line
// each, for the PCF configuration given. It exits 1 if the configuration is invalid.
//
//	umc-console serve --core-dir <dir> --ran-dir <dir> --gtp5g-tunnel <path> --source-ns <ns> --runs <dir> [--listen 127.0.0.1:8088]
//
// serves the console: a settings page that edits the usage limit and the throttling rules in
// <core-dir>/config/pcfcfg.yaml before a demo, and a live page that follows the latest run under
// <runs> while it goes on. The five flags are the arguments of demo.sh.
package main

import (
	"context"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"syscall"

	"github.com/free5gc/openapi/models"
)

const usage = `Usage:
  umc-console expect --pcfcfg <path> [--dnn internet --sst 1 --sd 010203]
  umc-console serve --core-dir <dir> --ran-dir <dir> --gtp5g-tunnel <path> --source-ns <ns> --runs <dir> [--listen 127.0.0.1:8088]
`

func main() {
	if len(os.Args) < 2 {
		fmt.Fprint(os.Stderr, usage)
		os.Exit(2)
	}
	var err error
	switch os.Args[1] {
	case "expect":
		err = runExpect(os.Args[2:], os.Stdout)
	case "serve":
		ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
		err = runServe(ctx, os.Args[2:])
		stop()
	default:
		fmt.Fprint(os.Stderr, usage)
		os.Exit(2)
	}
	if err != nil {
		fmt.Fprintf(os.Stderr, "umc-console %s: %v\n", os.Args[1], err)
		os.Exit(1)
	}
}

func runExpect(args []string, stdout io.Writer) error {
	flags := flag.NewFlagSet("expect", flag.ContinueOnError)
	pcfcfg := flags.String("pcfcfg", "", "PCF configuration file")
	dnn := flags.String("dnn", demoDnn, "DNN of the session")
	sst := flags.Int("sst", demoSst, "SST of the session's S-NSSAI")
	sd := flags.String("sd", demoSd, "SD of the session's S-NSSAI")
	if err := flags.Parse(args); err != nil {
		return err
	}
	if *pcfcfg == "" || flags.NArg() != 0 {
		return fmt.Errorf("--pcfcfg is required and takes no other argument")
	}
	if *sst < 0 || *sst > 255 {
		return fmt.Errorf("--sst %d not in 0..255", *sst)
	}

	cfg, err := readPCFConfig(*pcfcfg)
	if err != nil {
		return err
	}
	rules, _ := appliedRules(cfg, *dnn, &models.Snssai{Sst: int32(*sst), Sd: *sd})
	_, steps, err := expectedSteps(rules)
	if err != nil {
		return err
	}
	for _, s := range steps {
		if _, err := fmt.Fprintf(stdout, "%s %d %d\n", s.Label, s.ULKbps(), s.DLKbps()); err != nil {
			return err
		}
	}
	return nil
}

type serveFlags struct {
	set                                                  *flag.FlagSet
	coreDir, ranDir, gtp5gTunnel, sourceNS, runs, listen string
}

func newServeFlags() *serveFlags {
	f := &serveFlags{set: flag.NewFlagSet("serve", flag.ContinueOnError)}
	f.set.StringVar(&f.coreDir, "core-dir", "", "CORE_DIR of demo.sh: its config/pcfcfg.yaml is edited")
	f.set.StringVar(&f.ranDir, "ran-dir", "", "RAN_DIR of demo.sh")
	f.set.StringVar(&f.gtp5gTunnel, "gtp5g-tunnel", "", "GTP5G_TUNNEL of demo.sh: reads the UPF's QER")
	f.set.StringVar(&f.sourceNS, "source-ns", "", "SOURCE_NETNS of demo.sh")
	f.set.StringVar(&f.runs, "runs", "", "OUTPUT_PARENT of demo.sh: the run.* directories")
	f.set.StringVar(&f.listen, "listen", "127.0.0.1:8088", "address to serve on, loopback only")
	return f
}

func (f *serveFlags) parse(args []string) error {
	if err := f.set.Parse(args); err != nil {
		return err
	}
	if f.set.NArg() != 0 {
		return fmt.Errorf("unexpected argument %q", f.set.Arg(0))
	}
	return nil
}
