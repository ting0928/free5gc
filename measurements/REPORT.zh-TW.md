# free5GC 訂閱用量控制：同一個 PDU session 的兩次降速

此報告保留原始交付的數據。後續重跑、ULCL 與核心限速驗收見 [最終驗收清單](VALIDATION.md)。

測試 UE 連續下載 50 秒。接收端依序量到 **20.005、9.998、0.999 Mbps**。兩次變更都保留 PDU session 4，沒有靠斷線重建來改速率。UE 與 gNB 收到的上下行 Session-AMBR，均與 UPF 上同一條 QER 的上下行 MBR 相符。[封包與 QER 驗證](evidence/live/signalling.txt)；[接收端結果](evidence/live/analysis.txt)。

用交付版本的 PCF、SMF 和模擬器另跑一次 50 秒，三段中位數為 **20.001、10.001、0.999 Mbps**。同一個 session 再次完成兩次 NAS 與 NGAP 修改。以下圖表取自第一次觀測，沒有將不同次的控制面與接收端時間混算。[交付版本的流量](evidence/final/analysis.txt)、[訊號](evidence/final/signalling.txt)、[執行檔 SHA-256](evidence/final/versions.txt)。

## 訂閱如何改變正在傳輸的連線

此實驗使用 session-level 用量監控，而非 AF 贊助流量或 CHF 計費額度。`umDataLimits` 是營運者給的上限，`umData` 是實際剩餘額度。訂戶、DNN `internet`、S-NSSAI `1/010203` 與 limit ID `umc-limit-1` 決定本次適用的額度。上限是 **50 MiB，即 52,428,800 bytes**，不是十進位 50 MB。

```mermaid
sequenceDiagram
    participant UE
    participant R as gNB
    participant A as AMF
    participant S as SMF
    participant P as PCF
    participant D as UDR
    participant U as UPF
    S->>P: 建立 SM Policy
    P->>D: GET sm-data，查訂閱與餘額
    D-->>P: umDataLimits 與 umData
    P-->>S: Session Rule 引用 umDecs，要求 US_RE
    S->>U: PFCP 建立監控 URR 與 Session-AMBR QER
    loop 到達 50% 與 0% 剩餘額度
      U->>S: PFCP Session Report Request，VOLTH
      S->>P: SM Policy Update，US_RE 與 AccuUsageReports
      P->>D: PATCH sm-data，更新絕對餘額
      D-->>P: HTTP 204
      P-->>S: 修改後的 Session Rule 與下一個監控決策
      S->>U: PFCP Session Modification，Update QER
      U-->>S: Request accepted
      S->>A: N1N2MessageTransfer，NAS 與 N2 SM transfer
      A->>R: NGAP PDU Session Resource Modify Request
      R->>UE: NAS PDU Session Modification Command
      R-->>A: NGAP Resource Modify Response
      UE-->>A: 經 gNB 傳 NAS Modification Complete
    end
    S->>U: 釋放 PFCP session
    U-->>S: Deletion Response，剩餘監控報告 TERMR
    S->>P: 刪除 SM Policy，帶最終 AccuUsageReports
    P->>D: 有尾量時 PATCH 結算，重連時重新讀取
```

規範分工見[原始提案第 1、3、4 頁](../../CNDI%20Final%20Project%20Proposal.pdf)。TS 23.503 定義政策架構；TS 29.519 定義 [UDR 用量資料](https://raw.githubusercontent.com/jdegre/5GC_APIs/Rel-18/TS29519_Policy_Data.yaml)；TS 29.512 §4.2.4.10 定義用量回報；TS 29.244 定義 PFCP 的 URR、QER 與回報；TS 23.502 §4.3.3.2 定義 PDU session 修改。NAS 與 NGAP 的位元率再分別依 TS 24.501 與 TS 38.413 編碼。此實驗不是完整 3GPP 認證。

與提案文字有兩個差異。第一，session-level 的 `RefUmData` 放在 Session Rule，不放在單一流量的 PCC Rule。第二，SMF 已因 `US_RE` 發出更新請求，PCF 在該請求的回應送回新政策，不另發一份重複的 Update Notify。PCF 主動發起的 Notify 則由 SMF 的 `HandleSMPolicyUpdateNotify` 進入同一條套用路徑。本次封包不是一次獨立的 PCF callback 測試。

## 同一條 session 的四種證據

| 指標 | 第一階段 | 第一次降速 | 第二次降速 |
|---|---:|---:|---:|
| UPF 上同一條 QER 的 UL / DL (Mbps) | 200 / 100 | 10 / 10 | 1 / 1 |
| 接收端區間中位數 (Mbps) | 20.005 | 9.998 | 0.999 |
| 中位數樣本的起始時間範圍 (s) | [2, 8) | [15, 25) | [38, 47) |
| UDR 剩餘額度 (bytes) | 52,428,800 | 26,213,592 | 0 |
| NAS 與 NGAP 修改請求幀 | 不適用 | 115 | 418 |
| NGAP 成功回應幀 | 不適用 | 116 | 419 |
| NAS Complete 幀 | 不適用 | 119 | 424 |

![同一次連續下載在 UE 接收端的逐秒吞吐量](evidence/live/analysis/throughput.svg)

初始 20 Mbps 是流量產生器的送出目標，不是訂閱的初始速限。每次修改都以相同 AMF UE ID、RAN UE ID、PDU session ID 及網路發起的 PTI 0 配對；UPF 上 SEID 1、QER 1 維持不變。原始檔含 [iperf JSON](evidence/live/regression.json)、[控制面 pcap](evidence/live/regression.pcap)、[UE 與 gNB 日誌](evidence/live/terminal.log) 及 [PCF、SMF 事件](evidence/live/policy.log)。

| 從同一筆監控 URR 的 VOLTH 報告起算 | 降至 10 Mbps | 降至 1 Mbps |
|---|---:|---:|
| 送出 PFCP Update QER | 4.812 ms | 4.189 ms |
| UPF 接受該筆 PFCP 請求 | 5.067 ms | 4.461 ms |
| 第一個符合新速限的完整接收區間結束，上界 | 2.734 s | 2.967 s |

[延遲計算](analyze.py) 用 PFCP sequence 配對回應。接收端的判準是區間平均值不高於新限速的 115%。iperf 的起始 epoch 只有整秒精度，加上約一秒的取樣窗口，不能從這份資料得出「第幾毫秒開始掉包」。表中的 PFCP 數字是控制面耗時，不是第一個受限封包的時間，也不是多次實驗的延遲分布。

## 額度是否守恆

在未達第一次門檻就斷線的獨立案例，iperf 接收端收到 **1,000,800 bytes**，監控 URR 回報 **1,001,135 bytes**。兩者相差 **335 bytes，即應用層位元組的 +0.03347%**。UDR 扣除的恰為 1,001,135 bytes，與 URR 差 **0 bytes**。這是不同層的計數，不是每條連線都具有的固定誤差。[同一回合的原始輸入](evidence/step5-partial/)。

| 斷線時機 | 起始額度 | 已結算門檻 | 釋放尾量 | 重連讀回 |
|---|---:|---:|---:|---:|
| 第一次門檻前 | 52,428,800 | 0 | 1,001,135 | 51,427,665 |
| 第一次門檻後 | 51,427,665 | 25,214,408 | 7,653,930 | 18,559,327 |

兩列均來自[步驟五的修正版模組紀錄](../../UMC-step5-handoff.md)，不是本次 50 秒測試的另一部分。50 秒測試在額度耗盡後仍繼續送流量，此時 PCF 已停止該監控 URR。不能把整段接收量和耗盡時的最後用量相減當作計量誤差。也不能把多條計費 URR 相加來代替監控 URR。

## 一個 session、兩個 QoS flow

獨立的無磁碟 QEMU guest 載入候選 gtp5g。兩條 flow 共用一個 1,200 kbit/s 的 Session-AMBR，QFI 5 與 QFI 6 分別另設 400 及 1,000 kbit/s。每條流量各送 2 Mbit/s；測量使用接收端第 2 秒後、在 7.5 秒內結束的完整區間。這是 policer，不保證每個 flow 都能分到固定比例。

| 下載或上傳 | QFI 5 (kbit/s) | QFI 6 (kbit/s) | 兩流合計 (kbit/s) |
|---|---:|---:|---:|
| 各自單獨下載 | 400.0 | 1,001.4 | 不同回合，不加總 |
| 同時下載 | 348.7 | 919.9 | 1,268.5 |
| 同時上傳 | 400.0 | 798.4 | 1,198.4 |

下載合計比設定值高 5.7%，上傳低 0.1%。兩者通過腳本預設的穩態範圍，但不能宣稱每個取樣窗嚴格低於 1,200。把同一個 Session-AMBR 改成 700 後，QFI 6 量到 700.9；刪除 QFI 5 的專屬 QER 後，該 flow 仍受共用 QER 限制，量到 699.2。[核心版本](evidence/dual-flow/module.txt)；[完整 guest 輸出](evidence/dual-flow/guest.log)。

## 重現條件與限制

- 本次主實驗使用 Linux `7.0.0-44-generic`、Go `1.26.2`、Wireshark `4.6.4` 與 iperf `3.20`。沿用已驗證的基準，不主張為每個 upstream repo 的當日最新版本。
- PCF 在 `usageMonitoring.throttlingProfiles` 依宣告順序選第一個匹配 DNN、S-NSSAI 或兩者的 profile，套用整組規則；沒有匹配才回到 `throttlingRules`。[設定範例](../config/pcfcfg.yaml)。
- free5GC 基準 `8034b05bcd`、SMF `b07c0fc4f8`、PCF `2906287ac8`、UDR `6b6261d`、free-ran-ue `44abc3f9db`、獨立 gtp5g 基準 `dc493d40c4`。這些是修改前的基準，不是修改後的 HEAD。實際流量測試使用的 [NF binary SHA-256](evidence/live/versions.txt) 與[其餘 NF 基準](evidence/live/provenance.txt)另存。
- 50 秒實驗沿用 VM 原有 gtp5g `0.10.3`，不替換共享核心。修正尾量的模組及雙層限速候選分開驗收，不能把一個實驗說成同時驗證三者。
- ULCL 的 SMF 測試涵蓋新 anchor 的監控 URR 綁定及分 UPF 的回報識別。這不是多台 UPF 真實切換的吞吐證明。不同 anchor 同時送流時，各自門檻不等於全域瞬間門檻。
- 月重置在新 session 讀 UDR 時套用。隔離實驗把舊期餘額設為 10 bytes，過期日為 2026-12-01；建立 policy 後，UDR 讀回 52,428,800 bytes 與下一次重置日 2027-01-01。[重置前後的資料庫觀測](evidence/monthly/monthly.txt)。月底依 `startDate` 的日曆日期截斷。持續在線 UE 不會在午夜自動喚醒；舊期回報不扣新期用量。多個 PCF 副本之間沒有條件式更新保證。
- 額度延續的封包驗收是同一訂戶依序斷線與重連。沒有驗證多個同時使用同一額度的 PDU session，不能由這兩次結算推論跨 session 的並行扣款正確。
- `TimeThreshold` 未完成。此版核心與 netlink 沒有完整的期間計量及 TIMTH 回報鏈。SMF 會明確標示不支援，不用控制面計時器捏造 UPF 用量。

[重播與現場 demo 操作](README.md) · [投影片 PDF](slides.pdf) · [可編輯投影片](slides.md)。
