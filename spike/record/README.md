# Spike P0 — `record` qua CDP (2026-12-11)

Câu hỏi: bắt được MỌI script trang chạy (kể cả qua proxy Burp) không, và dùng thư viện CDP nào?

```powershell
cd E:\code\jsmin\spike\record
go run ./rodpoc                                  # headless, không proxy
go run ./rodpoc --proxy 127.0.0.1:8080           # qua Burp
go run ./rodpoc --headed --proxy 127.0.0.1:8080  # như `record` thật
$env:SPIKE_DEBUG=1; go run ./rodpoc              # in target attach + script parse
```

Trang mẫu (`fixture/`) có 11 loại script, mỗi loại một marker: script ngoài, inline,
`eval`, `new Function`, `import()` động, worker, `importScripts`, blob worker, iframe
cùng site, iframe khác site (OOPIF), service worker. Thêm 1 GET + 1 POST tới `/api/`.

## Kết quả (Chrome 157, Windows 11, rod v0.116.2)

| Lần chạy | Marker | Request quan sát |
|---|---|---|
| headless, không proxy | 11/11 | GET + POST, method đúng |
| headless, qua Burp 8080 | 11/11 | như trên |
| headed, qua Burp 8080 | 11/11 | như trên |
| proxy trỏ cổng chết (đối chứng) | 0/11 | — → chứng minh traffic thật sự đi qua proxy |

## Chốt
- **rod.** chromedp bỏ im lặng message của session nó không tự tạo
  (`browser.go`: `page, ok := b.pages[sessionID]; if !ok { continue }`) → session worker/SW/
  OOPIF tự auto-attach bị nuốt cả event lẫn reply. Muốn dùng phải fork. Không viết PoC
  chromedp — kết luận từ mã nguồn.
- rod dùng như CDP thô: `b.Event()` (có `SessionID`) + `proto.X{}.Call(b.PageFromSession(s))`.
  Launcher của rod tiện (tìm/khởi Chrome, flag tắt traffic nền).

## Công thức bắt đủ (bắt buộc cho P4)
1. `Target.setAutoAttach{autoAttach, waitForDebuggerOnStart, flatten}` ở **cấp browser**,
   rồi ở **mỗi session** mới (page/iframe/worker có con riêng).
2. Mỗi session: `Debugger.enable` → `Network.enable` (lỗi trên vài loại worker: bỏ qua)
   → `Target.setAutoAttach` → `Runtime.runIfWaitingForDebugger`. Sai thứ tự = mất script
   chạy sớm.
3. **Một target có thể bị attach 2 lần** (service worker: từ browser và từ page). Session thứ
   hai phải bỏ qua (chỉ `runIfWaitingForDebugger`), nếu không `Debugger.enable` **treo vĩnh
   viễn** và mất toàn bộ script của SW. Khoá chống trùng = `TargetID`.
4. `Debugger.scriptParsed` → `Debugger.getScriptSource` trên đúng session đó.
5. Flag: bỏ `disable-features=site-per-process` / `disable-site-isolation-trials` mặc định
   của rod (để OOPIF như trình duyệt thật); bỏ `enable-automation`; proxy cần
   `--proxy-bypass-list=<-loopback>` thì localhost mới đi qua Burp.
6. Chrome ≥136 cấm remote debugging trên profile mặc định → luôn dùng `--user-data-dir`
   riêng (khớp thiết kế profile theo role).

## Chưa kiểm / rủi ro còn lại
- **`navigator.webdriver = true`** ở cả headed lẫn headless dù đã bỏ `enable-automation`
  (Chrome tự bật khi bị điều khiển qua CDP). Trang có chống bot có thể chặn. CDP có
  `Emulation.setAutomationOverride` nhưng đó là né phát hiện → **chưa làm, chờ Glory quyết**.
- HTTPS qua Burp chưa thử: kế hoạch là `--ignore-certificate-errors` trên profile riêng
  (hoặc tin CA Burp trong Windows). Thử ở P4 trên target HTTPS thật.
- Chưa đo trên SPA lớn (vài trăm chunk): tốc độ `getScriptSource`, bộ nhớ.
