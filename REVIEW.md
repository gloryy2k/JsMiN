# REVIEW Phase 1 — jsmin + skill (2026-12-14)

Không phải nguồn sự thật (CLAUDE.md mới là). Đây là bằng chứng cho Phase 2.

## Điểm xuất phát (đã đo)

- `go build`, `go vet ./...` sạch; `go test ./...` pass hết (10 package).
- Benchmark a9: Juice recall 0.835 (81/97, found 92) / P@20 1.00 · crAPI 0.746 (44/59, found 54) / P@20 1.00 — khớp baseline.
- Dữ liệu thật: `lab-juice` = 2 lần nạp `record` cùng ngày (anon 140 sighting, customer 132); 192 entity
  (126 endpoint, 44 route, 13 param, 7 host, 2 lib, 0 secret). `lab` = 1 HAR + 1 fetch + 6 `reanalyze`.

## Điểm mạnh (có bằng chứng)

- **Bất biến giữ bằng cấu trúc:** một HTTP client (`internal/scope`), request head che `Authorization: [redacted]`
  (thấy trong `search_asset` trên `2227812737…@0`), body ngoài scope không lưu (`js` has_body=0: 1 asset).
- **MCP dùng được thật:** từ `get_entity` → `search_asset("rest/wallet/balance")` một lượt ra luôn service Angular
  (`fb1826ca…@1067066`: `host=this.hostServer+`/rest/wallet/balance`;get(){…http.get(this.host)…}put(t){…http.put(this.host,t)`).
  Kết quả bọc `untrusted_target_data`, phân trang, nhanh (`roles` 0.14 s).
- **Recall gần trần thụ động:** MISS còn lại phần lớn là route chỉ có ở server (`/metrics`, `/b2b/v2/orders`,
  `/identity/api/auth/jwks.json`…) — client không gọi, phân tích thụ động không thể bắt.

## Điểm yếu — xếp theo tác động

### Cao

1. **Endpoint `?` và endpoint observed là 2 entity tách rời.** lab-juice: 79 endpoint origin `?`, **33 trùng path**
   với endpoint origin thật (`127.0.0.1:3000`) → ~26% danh sách endpoint là bản sao. Hậu quả đo được:
   - `?/rest/wallet/balance` (code, roles anon+customer, **methods rỗng**, int 0.10) vs
     `http://127.0.0.1:3000/rest/wallet/balance` (observed, GET+PUT, chỉ customer, int 0.30). Không bên nào đủ.
   - Thẻ js-analyze [1] ghi "Guard phía client: không rõ (chỉ có từ request, không từ code)" — code nằm ngay ở
     `fb1826ca…@1067066` nhưng entity observed không trỏ tới.
   - Export OpenAPI đã gộp `?` vào base, nhưng `list`/`new`/`roles`/MCP thì không → mỗi view nói một kiểu.
2. **Method sót ở mẫu Angular phổ biến nhất** (`host=…; get(){return this.http.get(this.host)}`): 19/126 endpoint
   lab-juice không có method, gồm `?/rest/wallet/balance` ở trên. Benchmark **không đo method** (khớp theo path
   — `benchmark_test.go:60-77`) nên gate không thấy cả tiến lẫn lùi ở trục này.
3. **Body request không bao giờ được lưu** (`ingest.RequestHead`, `ingest.go:110` chỉ request line + header) — đúng
   thiết kế, nhưng:
   - `pentest-toolbelt` SKILL.md dòng 113 viết `record` là "Nguồn chính cho web: **body đủ**" → sai.
   - Thẻ js-analyze [1] khẳng định "body thật đã bị record lưu nhưng chưa mở" → **khẳng định sai trong sản phẩm
     giao người**, nhiều khả năng do dòng 113.
   - Tên field body (không cần giá trị) là thứ đáng giá nhất cho mass assignment/atz; hiện param chỉ có từ query
     (13 param cả project).
4. **`content_types` của observed luôn rỗng** dù head có `Content-Type: application/json`
   (`analyze.go:320` gán `[]string{}`). Sửa nhỏ.

### Vừa — độ tin của chính các con số

5. **Benchmark bão hoà, không bắt được tụt hạng:** P@20 = 1.00 cả hai app; top-20 toàn origin `?`, conf 0.70 /
   int 0.30 bằng nhau → thứ tự thực chất là theo chuỗi identity. Corpus chỉ bundle (không có observed), khớp path
   (bỏ method/origin). Gate chỉ bảo vệ "tìm thấy path", không bảo vệ rank/method/secret/route/lib.
6. **Câu hỏi lõi #1 "có gì mới từ lần trước" chưa từng được thử trên dữ liệu thật theo thời gian.** lab-juice có 2
   lần nạp cùng ngày (2 role) → `new` = đúng 21 mục của `roles` (cùng danh sách). Không có cặp "phiên bản app cũ →
   mới". Ledger mới được test đơn vị, chưa lab.
7. **Role-diff bị lẫn với độ phủ duyệt của người.** 21 mục "chỉ customer" đều là observed (bundle tĩnh Juice giống
   nhau 2 role) và có `POST /rest/user/login`, `POST /api/Users` (đăng ký) — "chưa thấy ở anon" chỉ vì phiên anon
   không bấm login. Nhãn trung thực, nhưng như danh sách BFLA thì nhiễu; chỉ 1/21 có int > 0.30.
8. **Thẻ js-analyze dựa vào hiểu biết sẵn về Juice** ("Juice có lỗ này thật", "lỗ Juice thật") thay vì evidence —
   vi phạm luật 5 của chính skill. Lab là app cố ý lỗi → đánh giá skill trên Juice thổi phồng độ hữu dụng.
   Con trỏ viết 8 ký tự (`31378d85@0`) thay vì 12 như skill quy định.
9. **`bfla.json` chưa đủ cho atz replay IDOR:** path `{p1}` không example, không body/content-type. Thẻ [3] tự ghi
   "Chưa lần ra: id thật quan sát được" — trong khi `raw_samples` của endpoint observed có URL thật.
   (Không example là quyết định P2 — cần Glory xem lại.)

### Thấp

10. CLI: `%-14v` trên slice đệm từng phần tử (`[GET            POST          ]`); `new`/`roles`/`stale` in `<nil>` cho
    route/host/lib (`ledger.go:171` luôn in `methods`); usage thiếu `fetch`, `doctor`.
11. `framework` của route không nhất quán trong một app Angular (lẫn `angular`/`spa`) — là attr nên đổi heuristic
    sẽ sinh `changed` giả.
12. Chuẩn hoá sót `/rest/track-order/b690-66acbb6b72665355` (slug có đuôi hex 16) → mỗi mã đơn một entity.
    Do chính sách bảo thủ; cần Glory quyết.

## Skill

- **js-analyze:** khung tốt (thứ tự bước, mẫu thẻ, điểm dừng 8 lần search). Yếu: (a) không cấm dùng hiểu biết sẵn
  về target làm bằng chứng (#8); (b) che secret chỉ là quy ước — agent có Read nên vẫn đọc được `blobs/`; có thể
  chặn cứng bằng rule deny trong settings (cần Glory duyệt đổi config); (c) mặc định "đào toàn bộ danh sách" tốn
  context, không có trần mặc định.
- **pentest-toolbelt:** tầng quyền rõ, đúng invariant. Sai: dòng 113 "body đủ" (#3). Thiếu: không nói role-diff bị
  ảnh hưởng bởi độ phủ duyệt (#7) — nên dặn người duyệt luồng login/đăng ký ở phiên anon.

## Đề xuất (chưa làm — chờ duyệt)

| # | Việc | Loại | Cần Glory? |
|---|---|---|---|
| A | Sửa dòng 113 toolbelt + thêm luật "không dùng hiểu biết sẵn về target" vào js-analyze; sửa thẻ [1] | doc | không (sửa sai) — báo |
| B | Observed `content_types` từ header (#4) | bug nhỏ | không |
| C | CLI hiển thị (#10) | bug nhỏ | không |
| D | Method qua field `this.host` (#2) + benchmark **báo cáo** tỉ lệ endpoint có method | analyzer a10 | có (đổi output; gate mới) |
| E | Gộp `?` với origin thật khi project có đúng 1 origin in-scope cùng path (#1), ở mức project như `dropNavigation` | thiết kế identity | **có** |
| F | Lưu **tên field** body JSON của request observed (bỏ giá trị) → param location=body (#3) | thiết kế dữ liệu | **có** |
| G | Example path param từ observed trong export OpenAPI (#9) | đảo quyết định P2 | **có** |
| H | Lab ledger theo thời gian: 2 tag image Juice → `new`/`changed` (#6) | test thực tế | không (local) |

---

# Phase 2 — Cật vấn kế hoạch còn lại (2026-12-14)

## 1. Hướng B (`jsmin listen` + extension Burp) — phản biện

**Sự thật đo được:**
- Khuôn atz `E:\code\atz\extensions\burp` = **972 dòng Java** + script build tải Montoya + harness mock intake.
  atz *vốn là server UI chạy lâu* nên listener là tự nhiên với nó; jsmin là CLI chạy-xong-thoát → `listen` là một
  chế độ vận hành mới (process sống, token, mutex ghi SQLite, cổng loopback).
- Cả 3 đường nạp đều bỏ body request (`ingest.go:182` HAR, `:224` Burp XML, `record.go:227`) và dedup theo
  sha256 → **nạp lại toàn bộ history nhiều lần là idempotent** (test P1: cùng file 2 lần → 0 mới).
- `record --proxy 127.0.0.1:8080` đã cho traffic chảy *đồng thời* vào Burp và jsmin, và bắt được thứ Burp không
  thấy (script `eval`/`Function`/blob worker qua `getScriptSource`). → `listen` cho **độ phủ JS thấp hơn** record.

**Lợi ích thật của B** chỉ còn ở traffic *không* đi qua `record`: browser tích hợp của Burp/trình duyệt khác, mobile
qua Burp. Mobile qua MASK là mitmproxy → HAR → `import` (đã có).

**Rủi ro B mà §10 chưa cân:**
- **Role bẩn:** một trình duyệt trong Burp hay đăng xuất/đăng nhập nhiều tài khoản; role gắn bằng nút trong
  extension → quên đổi một lần là `roles` (giá trị lõi #2) sai mà không ai biết. `record` tách profile mỗi role nên
  sạch. (Phase 1 #7 đã thấy role-diff nhạy với độ phủ duyệt ngay cả khi role sạch.)
- Thêm `http.Server` inbound vào tool mà invariant #2 nói "đúng một HTTP client" — hợp lệ nhưng làm phép kiểm
  `grep net/http` yếu đi.
- Chưa có bằng chứng ma sát: chưa engagement thật nào dùng jsmin (mọi dữ liệu là lab).

**So với A (`import --watch`):** extension A nếu có cũng cần proxy handler + nút bật/tắt + role → phần Java gần như
nhau; A chỉ bớt HTTP client/token. Nhưng có **A-lite không cần extension**: người "Ctrl+A → Save items" ghi đè cùng
một file, `jsmin import --watch file --role r` thấy mtime đổi thì nạp lại (idempotent nhờ dedup). Phía jsmin ≈ 30–50
dòng quanh `importPath` (`main.go:368`), không socket, không Java. Ma sát còn lại: ~5 giây thao tác Burp mỗi lần.

**Khuyến nghị:** **hoãn B.** Chạy jsmin trên 1 engagement thật trước (record + import). Nếu thấy ma sát thật ở
đường Burp → làm A-lite (`--watch`). Chỉ làm B khi A-lite vẫn chưa đủ, và khi đó phải có cách chống role bẩn.
→ **Đảo quyết định đã chốt ở §10 → cần Glory.**

## 2. Test thực tế còn thiếu — xếp theo tín hiệu / giờ

| Ưu tiên | Test | Vì sao | Công |
|---|---|---|---|
| 1 | **Ledger theo thời gian**: 2 tag image Juice (cũ → mới), `fetch`/`record` mỗi bản → `new`/`changed` | Câu hỏi lõi #1 chưa từng chạy trên dữ liệu thật (Phase 1 #6) | ~1 h, agent tự làm (local) |
| 2 | **Role admin trên Juice** → `roles --high admin --low customer/anon` | Câu hỏi lõi #2 ở tầng có ý nghĩa BFLA | ~15 phút **Glory lái Chrome** |
| 3 | **Engagement/SPA lớn thật** (có uỷ quyền) | Trả lời cả hiệu năng, nhiễu thật, và có cần B/A-lite không | Glory chọn target |
| 4 | APK thật lớn | jadx timeout, số `.java` giữ lại | Glory có APK |
| 5 | `fetch` trên Next/Vite thật | Đã có test tổng hợp | ~1 h |
| 6 | lib trên Vue/jQuery | interest lib 0.1, không CVE → giá trị thấp | thấp |
| 7 | crAPI chạy thật | Bundle đã nằm trong corpus; dựng đủ backend nhiều service tốn công, tín hiệu thêm ít | bỏ / để cuối |

## 3. Nợ Phase 1 chen lên trước tính năng mới

Lý do: B/A-lite chỉ đổ thêm dữ liệu vào; Phase 1 cho thấy chính dữ liệu đang có còn bị nhân đôi (#1), thiếu
method (#2), thiếu field body (#3). Nạp nhiều hơn mà chưa sửa → nhiều nhiễu hơn.

## 4. Kế hoạch Phase 3 đề xuất (theo thứ tự)

| Bước | Việc | Cần Glory? |
|---|---|---|
| 1 | A: sửa toolbelt dòng 113, js-analyze thêm luật "không dùng hiểu biết sẵn về target", sửa thẻ [1] | báo sau khi làm |
| 2 | B + C: observed `content_types`; hiển thị CLI (`<nil>`, đệm slice, usage) | không |
| 3 | Benchmark **báo cáo** thêm: % endpoint có method, số cặp `?`/origin trùng path (chỉ log, chưa gate) | không — đưa vào gate thì **có** |
| 4 | D: analyzer a10 — method qua field `this.host` | **có** (nâng baseline nếu đổi) |
| 5 | E: gộp `?` với origin thật khi project có đúng 1 origin in-scope cùng path (mức project, như `dropNavigation`) | **có** (thiết kế identity) |
| 6 | F: lưu tên field body JSON/form của request (bỏ giá trị) → param `location=body`, ở cả 3 đường nạp | **có** (thiết kế dữ liệu) |
| 7 | Test thực tế #1 (ledger theo thời gian) — chạy sau 4–6 để đo luôn `changed` của a10 | không |
| 8 | Test #2 (admin) | Glory lái |
| 9 | G: example path param từ observed trong export OpenAPI | **có** (đảo quyết định P2) |
| 10 | Engagement thật → quyết B / A-lite / không làm | **có** |
