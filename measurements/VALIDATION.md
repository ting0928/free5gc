# CNDI 最終驗收

以原始提案第 1 至 11 步與 Step 8 交接文件為準。2026-12-07 在隔離的 Linux 實驗室重建 PCF、SMF 和 free-ran-ue，重跑降速、額度延續及選做功能。測試沿用固定的 UDR 與其他 NF 執行檔。50 秒主實驗用主機原有的 gtp5g；釋放、ULCL 與核心功能測試用無磁碟 guest 內的候選模組。主機模組與原有 network namespaces 未更換。

[原始碼基準與 patch SHA-256](source-patches/manifest.tsv) · [環境與執行檔 SHA-256](evidence/validation/checks/provenance.txt) · [主實驗模組與模擬器 SHA-256](evidence/validation/live/versions.txt)

## 提案逐項結果

| 步驟 | 結果 | 證據與限制 |
|---|---|---|
| 1. 規範與流程 | 交付 | [報告](REPORT.zh-TW.md) 的流程圖涵蓋 UDR、PCF、SMF、UPF、AMF、gNB 和 UE，並列出所用的 3GPP 規範。不是完整的 3GPP 認證。 |
| 2. 固定版本、灌資料及模擬器 | 通過固定版本驗收 | [seed](evidence/validation/live/seed.log) 兩次皆為 `PATCH sm-data` 204、`GET` 200。使用隔離的 OAuth 關閉模式；未驗證部署用的授權流程。使用固定基準，不聲稱各 NF 都是當日上游 `main`。 |
| 3. 讀訂閱額度並發出監控政策 | 通過，引用位置有差異 | [政策紀錄](evidence/validation/live/policy.log) 顯示 50 MiB 訂閱與首個 25 MiB 門檻；重連案例證實 PCF 讀回 `umData`。Session-level `RefUmData` 放在 Session Rule，不是提案文字的 PCC Rule。 |
| 4. 在 UPF 建立監控 URR | 通過 | [封包](evidence/validation/live/regression.pcap) 與 [政策紀錄](evidence/validation/live/policy.log) 顯示監控 URR 9，先裝 26,214,400 bytes，再更新下一個門檻。驗收不把 charging URR 計入。 |
| 5. 達門檻與釋放時回報 | 通過 | `VOLTH` 觸發 `US_RE`；候選模組的釋放案例見下表。只用監控 URR 的 `TERMR` 核對 UDR 扣款。 |
| 6. 可配置降速、寫回 UDR | 通過功能，訊息路徑有差異 | [UDR 紀錄](evidence/validation/live/udr-patch.log) 保留 `PATCH sm-data` 204。只把匹配 `internet` 與 `1/010203` 的設定改為 8 Mbps，使用相同 PCF 執行檔，UPF、UE、gNB 均改用 8 Mbps。[設定驗收](evidence/validation/checks/profile.txt)。PCF 在 `US_RE` 回應中下發變更，不另發獨立的 PCF Update Notify。此次未驗證該獨立回呼。 |
| 7. UPF 落實 Session-AMBR | 通過 | PFCP 接受兩次 `Update QER`，同一條 QER 改為 UL/DL 10 Mbps、1 Mbps。[QER 與接收速率驗證](evidence/validation/checks/signalling.txt)。 |
| 8. 網路發起 NAS、NGAP 修改 | 通過 | 兩組請求都有 NGAP 成功回應與 NAS Complete，PDU session 保持為 4。UE、gNB 與 UPF 的 UL/DL 數值相符。[解碼結果](evidence/validation/checks/signalling.txt) · [終端紀錄](evidence/validation/live/terminal.log)。 |
| 9. 量化評估 | 通過實驗室驗收 | 本頁分開列出接收速率、控制面延遲、資料面觀測上界、用量誤差和重連驗收。逐秒資料與圖表見下文。 |
| 10. 選做 | 部分通過 | 候選模組的兩層限速通過測試容差。月額度在建立政策時重置。核心 duration 已能量測，但完整 `TimeThreshold` 未完成。 |
| 11. 報告、demo、簡報 | 交付 | [報告 PDF](REPORT.zh-TW.pdf)、[八頁簡報](slides.pdf)、[demo 操作](README.md)、[PCF 測試](evidence/validation/checks/pcf-tests.txt)、[SMF 測試](evidence/validation/checks/smf-tests.txt)、[模擬器測試](evidence/validation/checks/ran-tests.txt)。本次不等同上游或課程審查。 |

## 觀測值

一次 50 秒的 reverse UDP 下載，offer rate 20 Mbps，不是初始 Session-AMBR。接收端分段中位數為 **19.999、9.999、0.998 Mbps**。[逐秒 CSV](evidence/validation/checks/analysis/receiver.csv) · [圖表](evidence/validation/checks/analysis/throughput.svg) · [iperf 原始輸出](evidence/validation/live/regression.json)

| 從 `VOLTH` 報告起算 | 降至 10 Mbps | 降至 1 Mbps |
|---|---:|---:|
| PFCP 接受 `Update QER` | 5.571 ms | 4.789 ms |
| 首個符合新速限的完整接收區間結束，上界 | 2.874 s | 2.107 s |

延遲取自[同一回合的 PFCP 和接收端](evidence/validation/checks/analysis/latency.csv)。接收端依 1 秒區間採樣，不能據此得知第一個受限封包的時間。主實驗只實測下行吞吐量；雙向速率是訊號與 QER 的設定值。

| 候選核心案例 | 接收端 bytes | `VOLTH` bytes | `TERMR` bytes | UDR 扣款 bytes | 重連額度 bytes |
|---|---:|---:|---:|---:|---:|
| [第一門檻前釋放](evidence/validation/partial/accounting.txt) | 17,502,000 | 0 | 17,504,029 | 17,504,029 | 34,924,771 |
| [ULCL 切換且跨第一門檻後釋放](evidence/validation/ulcl/accounting.txt) | 32,119,200 | 26,214,969 | 5,928,631 | 32,143,600 | 20,285,200 |

兩次 UDR 扣款都與監控報告逐 byte 相等。URR 比應用層接收量分別多 2,029 bytes（0.01159%）與 24,400 bytes（0.07597%），不可用已停止計量的 50 秒回合估算此誤差。ULCL 在同一個 session 先走 primary、再走 edge；依時間與 UDP 流比對各自的 GTP-U anchor。共用 access UPF 的 URR 9 達門檻後，更新同一條 QER 1，再於釋放時回報尾量。[路由與 PFCP 核對](evidence/validation/ulcl/routing.txt) · [ULCL 驗收輸出](evidence/validation/ulcl/verdict.txt)。這不是 CHF 計費同步，也不保證不同 access UPF 間即時共享額度。

- [月重置](evidence/validation/live/monthly.txt)。新政策把已過期的 10 bytes 餘額恢復至 52,428,800 bytes，並持久化下一個月界。未證明持續在線 UE 會在午夜改變速率，也未驗證多個 PCF 副本的並行扣款。
- [雙層限速](evidence/validation/checks/kernel.txt)。候選核心在 guest 以 netlink 設 400、1,000 kbit/s 的 flow MBR 及 1,200 kbit/s 的共用 AMBR。兩流 DL 合計約 1,265.92 kbit/s、UL 約 1,200.16 kbit/s。兩者符合腳本容差，不是每一個取樣窗都嚴格低於 1,200。將共用 QER 改為 700、刪除其中一條 flow QER 後，兩個案例都仍受共用限速。
- [核心 duration](evidence/validation/checks/kernel.txt)。候選 guest 通過 dormant、immediate、UL/DL query、終止、舊 volume 格式與 50 筆報告批次；基準模組缺 duration 屬性而失敗。沒有端到端的 PFCP `TIMTH` 或 SBI duration 鏈。SMF 仍忽略 `TimeThreshold`。

## 離線重播

在 `measurements/` 執行。不需要啟停 NF、存取資料庫或換核心模組。

```sh
python3 verify-signalling.py evidence/validation/live
python3 analyze.py evidence/validation/live --case regression --out-dir /tmp/umc-validation-replay
replay=$(mktemp -d)
cp evidence/validation/ulcl/{primary.json,edge.json,control.pcap,before-release.txt,after-release.txt} "$replay/"
gzip -dc evidence/validation/ulcl/gtp.pcap.gz > "$replay/gtp.pcap"
python3 verify-ulcl.py "$replay"
```

ULCL 的公開 GTP capture 只保留本次 iperf UDP 資料幀，不含其他 GTP 封包。`verify-ulcl.py` 重播門檻、QER 和總扣款；上表的終止差額與重連額度另外以 `before-release.txt`、`after-release.txt`、`reconnect.txt` 和 `control.pcap` 互相核對。輸入資料各屬同一次測試，不混用舊報告的封包。原始 50 秒回合與 Step 5 釋放回合也已重播，結果仍與各自保存的資料相符。
