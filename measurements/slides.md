---
marp: true
theme: default
paginate: true
size: 16:9
style: |
  section { font-family: "Noto Sans CJK TC", "Microsoft JhengHei", sans-serif; }
  table { font-size: 0.78em; }
---

<!-- _class: lead -->

# 超量降速，不必斷線

## free5GC 的用量監控與 Fair Usage Policy

50 MiB 訂閱。一次 50 秒的 UDP 下載。兩次降速，同一條 PDU session。

---

# 先分清三種觀測值

| 觀測值 | 代表什麼 | 在驗證中的用途 |
|---|---|---|
| `iperf` receiver application bytes | 接收端應用程式收到的位元組 | 對照實際收到的資料 |
| 監控 `URR` bytes | 指定監控 URR 統計的用量 | 作為釋放時的結算來源 |
| UDR remaining | UDR 保存的剩餘額度 | 驗證結算後的持久狀態 |

步驟 5 部分資料的觀測值如下。

- 接收端：`1,000,800` bytes
- 監控 URR：`1,001,135` bytes
- UDR remaining：`51,427,665` bytes
- URR 減接收端：`+335` bytes，`+0.03347%`

`iperf` 只作對照。驗收以監控 URR 結算，不能要求兩者逐 byte 相等。

---

# 控制面訊息不是資料面到達

| 測試速率 | NAS 與 NGAP | PFCP ACK | 回報後第一個符合條件的接收區間 |
|---:|---|---:|---:|
| 10 Mbps UL/DL | request `#115`，response `#116`，NAS complete `#119` | `5.067 ms` | `2.734 s` 內結束 |
| 1 Mbps UL/DL | request `#418`，response `#419`，NAS complete `#424` | `4.461 ms` | `2.967 s` 內結束 |

- 兩組訊號都記錄為 session `4`、SEID/QER `(1, 1)`。
- NAS 與 NGAP 序列說明控制面流程已走到對應訊息。
- PFCP ACK 是控制操作的回應時間。
- ACK 時間不等於接收端資料抵達時間，也不等於接收速率。

---

# 資料面結果是接收端的區間中位數

![UDP 接收端吞吐量](evidence/live/analysis/throughput.svg)

20 Mbps 是產生器送出的流量，不是初始速限。初始 QER 允許下行 100 Mbps。

在 2–8、15–25、38–47 秒的區間，接收端中位數分別是 **20.005、9.998、0.999 Mbps**。

---

# 步驟 5 把釋放時的尾量寫回 UDR

下表的門檻量與終止尾量都來自同一條監控 URR。

| 釋放時機 | 起始額度 | 已回報門檻量 | 終止尾量 | 釋放後 UDR | 重連起始額度 |
|---|---:|---:|---:|---:|---:|
| 第一門檻前 | 52,428,800 | 0 | 1,001,135 | 51,427,665 | 51,427,665 |
| 跨過第一門檻後 | 51,427,665 | 25,214,408 | 7,653,930 | 18,559,327 | 18,559,327 |

- 第一門檻前釋放會扣除終止尾量 `1,001,135` bytes。
- 跨過門檻後，剩餘額度同時扣除已回報門檻量與終止尾量。
- UDR 的釋放後數值等於重連起始額度，顯示結算狀態已保存。

---

# 演示時依序交叉核對

1. **定位 session。** 從 NAS、NGAP 與 PFCP 證據確認 session `4` 與 QER `(1, 1)`。
2. **展示控制面。** 指出 request、response、NAS complete，以及兩次 PFCP ACK 時間。
3. **展示資料面。** 播放 `throughput.svg`，再報出三個 receiver 區間中位數。
4. **展示用量差異。** 同時列出 `iperf` application bytes、監控 URR bytes 與 UDR remaining。
5. **展示釋放結算。** 比對表中的「釋放後 UDR」與「重連起始額度」。

判讀順序要把控制面回應、資料面抵達與 UDR 持久化分開。三者不能用單一 ACK 或單一位元組計數互相代替。

---

# 加分實驗不混入主測試

| 實驗 | 設定 | 實際讀值 |
|---|---|---|
| 個別 QoS flow 下載 | QFI 5 為 400、QFI 6 為 1,000 kbit/s | 分開量得 400.0、1,001.4 kbit/s |
| 兩條 flow 共用限速 | Session-AMBR 為 1,200 kbit/s | 同時下載合計 1,268.5；上傳合計 1,198.4 kbit/s |
| 月額度逾期後重新建立 policy | 舊期剩 10 bytes，新期上限 50 MiB | UDR 恢復到 52,428,800 bytes，並寫入下月日期 |

共用速限不是每個短區間的嚴格上限，下載高出 5.7%。月重置在建立 policy 時執行，不會在午夜喚醒持續在線的 UE。時間用量門檻未實作。

[雙流量紀錄](evidence/dual-flow/guest.log)；[UDR 重置紀錄](evidence/monthly/monthly.txt)。

---

# 可以證明什麼？

**超量後不中斷。** 同一條 session 的控制面回應、核心 QER 與接收端曲線都對得上。

**斷線不退回滿額。** 獨立的釋放實驗驗證門檻前、門檻後兩種斷線時機。

**不能外推到所有環境。** 這是實驗室模擬 UE、單一 PCF，不是商網部署，也不是毫秒級資料面延遲保證。

證據來源：[live analysis](evidence/live/analysis.txt)、[signalling](evidence/live/signalling.txt)、[step5 partial analysis](evidence/step5-partial/analysis.txt)、[UMC step 5 handoff](../../UMC-step5-handoff.md)。
