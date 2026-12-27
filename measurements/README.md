# 重播用量降速實驗

最新驗收與提案逐項對照見 [驗收清單](VALIDATION.md)。本頁仍保留原始交付的重播範例。

從本目錄執行。離線重播只需要 Python 3 與 `tshark`。封包使用 Wireshark 4.6.4 解碼。不要為了重播而啟動核心網、清除 MongoDB 或重載核心模組。

```sh
python3 verify-signalling.py evidence/live
python3 analyze.py evidence/live --case regression --out-dir /tmp/umc-curve
python3 analyze.py evidence/step5-partial --case partial --out-dir /tmp/umc-tail
python3 ../../umc-step5/check.py ../../umc-step5/evidence
```

第一行應列出 session 4 的兩次修改，每次都有一筆 NGAP 成功回應與一筆 NAS Complete。第二行產生 `receiver.csv`、`latency.csv` 與 `throughput.svg`。第三行顯示 URR 比應用層多 335 bytes。第四行另外檢查兩次重新連線的起始額度。

將前兩行的 `evidence/live` 換成 `evidence/final`，可重播最後一次重新編譯後的驗收。該次執行包含過期月額度、兩次速率變更及正常釋放。[最後一次流量結果](evidence/final/analysis.txt)、[原始測試的離線重播輸出](evidence/final/offline-replay.txt)、[PCF](evidence/final/pcf-tests.txt)、[SMF](evidence/final/smf-tests.txt) 與[模擬器](evidence/final/ran-tests.txt)測試結果均已保留。

## 套用交付的原始碼

目前工作目錄已含修改，不要再套 patch。若要在新的 checkout 重建，先依 [step 5 交接](../../UMC-step5-handoff.md) 還原四個基準，再將 free-ran-ue checkout 至 `44abc3f9db`。從本目錄取得 patch 的絕對路徑：

```sh
P="$(pwd)/source-patches"
git -C /path/to/free5gc apply "$P/free5gc-config.patch"
git -C /path/to/free5gc/NFs/pcf apply "$P/pcf.patch"
git -C /path/to/free5gc/NFs/smf apply "$P/smf.patch"
git -C /path/to/free-ran-ue apply "$P/free-ran-ue.patch"
git -C /path/to/gtp5g apply "$P/gtp5g.patch"
```

每個 patch 都對應獨立的 repo。[基準與 SHA-256](source-patches/manifest.tsv) 可用來核對來源。請把套用後的 `config/pcfcfg.yaml` 複製到實驗專用 `CORE_DIR/config/`，然後重建 PCF、SMF 與模擬器。

gNB 與 UE 請使用同一份重建的 `free-ran-ue`。模擬器在已建立的 session 上用有長度欄位的 TCP 訊框傳送 NAS，不能把新版 gNB 和舊版 UE 混用。這個訊框是模擬器內部傳輸，不是新增的 3GPP 資訊元素。

## 查看原始封包

```sh
tshark -o nas-5gs.null_decipher:TRUE -r evidence/live/regression.pcap \
  -Y 'ngap.procedureCode == 26 || nas-5gs.sm.message_type == 0xcc' \
  -T fields -e frame.number -e ngap.pDUSessionID -e nas-5gs.sm.message_type \
  -e ngap.pDUSessionAggregateMaximumBitRateUL -e ngap.pDUSessionAggregateMaximumBitRateDL
```

`null_decipher` 適用本次模擬器協商的 NEA0，不適用開啟非零 NAS 加密的網路。封包僅保留 PFCP 與此次變更的 NGAP、NAS，不包含註冊流程。完整的 UE 與基地台速率值在 [terminal.log](evidence/live/terminal.log)。

## 建立新的一次實驗

使用專用 Linux 測試 VM。需要 `iproute2`、`tcpdump`、`tshark`、`iperf3`、`jq`、支援 HTTP/2 的 `curl`、MongoDB server、shell 與 database tools、`sudo -n`、gtp5g 模組與對應的 `gtp5g-tunnel`。主實驗不修改載入中的模組或其全域 QoS 設定。QoS 未啟用時腳本拒絕開始。

1. 在專案的 `free5gc/NFs/smf` 及 `free5gc/NFs/pcf` 各自以 Go 1.26.2 執行 `CGO_ENABLED=0 go build -o "$CORE_DIR/bin/smf" ./cmd` 及 `CGO_ENABLED=0 go build -o "$CORE_DIR/bin/pcf" ./cmd`。`CORE_DIR` 應是實驗專用目錄，內含其餘 NF 執行檔、`config/` 和 `cert/`。不要覆寫正在服務的執行檔。
2. 在本專案的 `free-ran-ue` 執行 `CGO_ENABLED=0 go build -o build/free-ran-ue .`。記下此目錄的絕對路徑作為 `RAN_DIR`。使用實驗的 loopback 核心網設定、`10.0.1.2` 的 gNB、`10.0.2.2` 的 UE 與可用的 `imsi-208930000000001` 測試訂閱。`SOURCE_NS` 是含該訂閱的來源 namespace。腳本只從它讀取這個訂戶，不會帶入已用餘額。
3. 設定 `GTP5G_TUNNEL` 為工具的絕對路徑。以一般使用者執行：

```sh
SEED_FIXTURE=1 bash demo.sh "$CORE_DIR" "$RAN_DIR" "$GTP5G_TUNNEL" "$SOURCE_NS" "$HOME/umc-runs"
```

此模式只在新 namespace 的 NRF 設定副本停用 OAuth，並驗證兩次寫入相同額度都得到 `PATCH 204`、`GET 200`。預設不設 `SEED_FIXTURE`，會保留原設定，並要求來源已有 50 MiB 訂閱上限。`seed-quota.sh` 在一般授權模式從環境取得 `UDR_BEARER_TOKEN`，不會輸出 token。訂閱上限由 provisioning 寫入，剩餘額度由 `PATCH sm-data` 寫入。不是用 `PUT usage-monitoring`。

`LIMIT_BYTES` 指定訂閱上限（bytes，預設 52428800，即 50 MiB）：`SEED_FIXTURE=1` 時寫入資料庫，否則只用來檢查來源已有的上限。若已在 `console/` 執行 `go build -o umc-console .`，腳本會用 `umc-console expect` 從這次複製的 `pcfcfg.yaml` 算出要等待的 QER 速率，沒有這個執行檔時沿用固定的 10 Mbps 與 1 Mbps。

`TRAFFIC_SECONDS` 指定 iperf3 送 20 Mbps 下行流量的秒數（預設 50，最多 86400）。設為 `0` 時流量會一直送：所有降速步驟都出現後，腳本印出 `touch <Evidence 目錄>/stop`，執行它就會停止流量並完成這次 run，`regression.json` 會記錄 iperf3 被中斷。設成秒數時，在最後一次降速之後建立這個檔案也會提早停止。停止方式不用按鍵：sudo 的 `use_pty` 會讓背景的 sudo 讀走 terminal 的輸入。

再加 `MONTHLY_FIXTURE=1` 會在此隔離副本設定已逾期的月額度與 10 bytes 舊餘額。`monthly.txt` 記錄 PCF 建立 policy 後的餘額與下一個重置日期。

4. 把輸出第一行 `Evidence:` 的目錄代入上面的 `verify-signalling.py` 與 `analyze.py`。`private/` 含訂閱資料、MongoDB 與憑證副本，不得上傳或打包分享。關閉 namespace 不會自動清除此目錄。

兩支腳本以 `console/umc-console expect` 讀這次 run 的 `private/config/pcfcfg.yaml`，得出應出現的降速步驟，所以在 console 改過額度或規則後也能檢查。接收端區段依實際降速時間切分：變更後 3 秒起、下一次變更前 2 秒止。不足 3 個區間的區段會標示 not checked，不判失敗。`analyze.py` 另以 `policy.log` 記錄的起始額度減去監控 URR 總量，核對 UDR 的最後餘額。設定檔不在 run 目錄時，用 `--pcfcfg` 指定當次的 `pcfcfg.yaml`。session 不是 `internet`、`1/010203` 時，另加 `--dnn`、`--sst`、`--sd`。`evidence/` 內的紀錄沒有設定檔，仍以原本的 10、1 Mbps 兩階與固定區段檢查，輸出不變。

## 獨立驗證兩層限速

`dual-flow.sh` 是拋棄式 guest 的 PID 1，不可在主機執行。`run-dual-flow.sh` 只編譯候選模組，再把它放入無磁碟 QEMU guest 的 initramfs。它不對主機執行 `insmod` 或 `rmmod`。需要相符的 kernel image、headers、`busybox`、`cpio`、`gtp5g-link`、`gtp5g-tunnel`、`qemu-system-x86_64`。guest 也使用 `ip`、`iperf3`、`jq`。

```sh
bash run-dual-flow.sh ../../gtp5g /path/to/matching/bzImage /tmp/umc-dual
```

只有序列主控台輸出 `DUAL_FLOW_PASS` 才算通過。不能以 `make` 成功或看到兩個 QER ID 取代流量測試。
