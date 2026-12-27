# umc-console

The management console of the UMC demo (`measurements/demo.sh`). It has two subcommands:
`expect` prints the QER steps a PCF configuration produces, and `serve` runs the web console.

## expect

```
umc-console expect --pcfcfg <path> [--dnn internet] [--sst 1] [--sd 010203]
```

Reads a PCF configuration and prints the Session-AMBR changes that demo.sh waits for, one
`<label> <ul_kbps> <dl_kbps>` line per change. The configuration is checked with the PCF's own
validation first.

| Flag | Default | Meaning |
|---|---|---|
| `--pcfcfg` | (required) | PCF configuration file, such as `$CORE_DIR/config/pcfcfg.yaml` |
| `--dnn` | `internet` | DNN of the session |
| `--sst` | `1` | SST of the session's S-NSSAI, 0 to 255 |
| `--sd` | `010203` | SD of the session's S-NSSAI |

The rules come from the throttling profile that matches the session, or from the default
`throttlingRules` when no profile does. Then:

- A rule at 100% or more sets the rate from session setup on; it is not a change, so it is not
  printed.
- A rule with the same rate as the one before it changes nothing, so it is skipped.
- The labels are `mid` and `low` when there are exactly two changes, and `step1`, `step2`, ...
  otherwise.
- Rates are in kbps, as `gtp5g-tunnel list qer` shows them.

```
$ ./umc-console expect --pcfcfg "$CORE_DIR/config/pcfcfg.yaml"
mid 10000 10000
low 1000 1000
```

The steps go to stdout; the PCF's "Read config" log line goes to stderr. The exit status is 1
when the configuration is invalid, when the SMF cannot encode a rate, or when no rule changes the
rate. demo.sh runs `expect` on its copy of `pcfcfg.yaml` when `measurements/console/umc-console`
exists, and waits for each printed QER in turn. After the run, `verify-signalling.py` and
`analyze.py` run `expect` on the same copy, `<run>/private/config/pcfcfg.yaml`, to check the run
against the steps it should show.

## serve

```
umc-console serve --core-dir <dir> --ran-dir <dir> --gtp5g-tunnel <path> --source-ns <ns> --runs <dir> [--listen 127.0.0.1:8088]
```

Runs the web console. The first five flags are the five arguments of demo.sh.

| Flag | demo.sh argument | Used for |
|---|---|---|
| `--core-dir` | `CORE_DIR` | The settings page reads and writes `<dir>/config/pcfcfg.yaml` |
| `--ran-dir` | `RAN_DIR` | The demo.sh command line the settings page shows |
| `--gtp5g-tunnel` | `GTP5G_TUNNEL` | Reading the UPF's QER, and the command line |
| `--source-ns` | `SOURCE_NETNS` | The command line |
| `--runs` | `OUTPUT_PARENT` | The live page follows the newest `run.*` directory here |
| `--listen` | | Address to serve on, `127.0.0.1:8088` by default; loopback addresses only |

```sh
./umc-console serve \
  --core-dir "$CORE_DIR" --ran-dir "$RAN_DIR" --gtp5g-tunnel "$GTP5G_TUNNEL" \
  --source-ns "$SOURCE_NS" --runs "$HOME/umc-runs"
```

Open http://127.0.0.1:8088/. Ctrl+C stops the console.

- **Settings**: edit the usage limit and the throttling rules before a demo. Every change is
  checked as you type: the PCF's validation, the SMF's rate encoding, and an estimate of when each
  step happens. Saving backs up `pcfcfg.yaml` to `pcfcfg.yaml.bak.<date>-<time>`, rewrites only
  its `usageMonitoring` block, and shows the demo.sh command line to run. Saving is refused while
  a demo runs, because demo.sh copies the configuration when it starts.
- **Live**: follows the newest run: the remaining quota with its thresholds; the Session-AMBR of
  the PCF, the UPF's QER, the gNB and the UE side by side; and the UE's downlink throughput with
  the SMF's QER updates.

While a demo runs, the live page reads the UPF's QER, the UE's `ueTun0` counters and the run's
MongoDB with `sudo -n` in the demo's namespaces, so it needs passwordless sudo for these commands
or cached sudo credentials. Without them, those values show as errors, and the remaining quota
comes from the PCF log instead.
