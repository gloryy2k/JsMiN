# js-analyze — checklist và công thức search

Regex là Go RE2 cho `search_asset` (`(?i)` = không phân biệt hoa thường; không có lookbehind).
Bắt đầu hẹp; `limit` 5–10; thêm `asset` khi đã biết file.

## A. Từ khoá path đáng chú ý (bước 2)

`admin` `internal` `manage` `debug` `test` `dev` `staging` `export` `import` `download`
`upload` `file` `backup` `config` `setting` `feature` `flag` `token` `key` `secret` `auth`
`impersonat` `sudo` `role` `permission` `user/all` `users` `report` `log` `metrics` `health`
`graphql` `ws` `socket` `webhook` `callback` `redirect` `proxy` `url` `fetch` `render`
`preview` `invite` `reset` `verify` `otp` `coupon` `price` `refund` `order` `payment`

## B. Tên param đáng chú ý

- Phân quyền: `role` `roles` `isAdmin` `admin` `is_staff` `permission(s)` `scope` `group`
  `tenant` `org(anization)?Id` `owner(Id)?` `userId` `user_id` `accountId` `uid`
- Tiền/trạng thái: `price` `amount` `discount` `coupon` `quantity` `status` `state`
  `verified` `approved` `paid` `credit` `balance`
- URL/đường dẫn (SSRF, redirect, path traversal): `url` `uri` `link` `redirect` `next`
  `return(Url|To)?` `callback` `dest` `target` `path` `file(name)?` `template` `host`
- Debug: `debug` `test` `dev` `trace` `verbose` `internal`

## C. Checklist lõi theo loại mục (bước 3)

**Endpoint (mọi endpoint trong danh sách)**
- [ ] Method thật (lời gọi, interceptor, wrapper) — không đoán GET.
- [ ] Base/origin thật; có nhiều base (api vs admin-api vs staging) không.
- [ ] Path param: id kiểu gì (số tăng dần → IDOR dễ; UUID → vẫn IDOR nếu lộ ở chỗ khác).
- [ ] Body: liệt kê field; field không có trong form UI (gán cứng, lấy từ state/localStorage).
- [ ] Auth header được gắn ở đâu; endpoint có bị loại khỏi interceptor không (gọi không auth).
- [ ] Role nào gọi (role_diff, sighting); route/guard nào dẫn tới lời gọi.
- [ ] Có phiên bản khác (`v1`/`v2`/`v3`, `/api` vs `/rest`) cho cùng chức năng → bản cũ có thể
      thiếu kiểm soát.

**BFLA** (endpoint chỉ thấy ở role cao): guard client là gì; endpoint có trong bundle của role
thấp không (`search_asset` path đó, xem asset có sighting role thấp không qua `get_entity`).
Cách kiểm: cùng request bằng token role thấp.

**IDOR**: id lấy từ đâu (URL, response trước, localStorage); có endpoint liệt kê id
(`/all`, `/list`, search) giúp đoán id của người khác. Cách kiểm: 2 tài khoản cùng role.

**Mass assignment**: object gửi lên được spread từ state/form (`{...user}`,
`Object.assign`) hay field cứng; response của GET cùng resource có field nhạy cảm (`role`,
`isAdmin`) mà PUT/PATCH gửi lại nguyên object. Cách kiểm: thêm field §B vào body.

**Secret**: loại (prefix), giá trị thô, public by design hay không, dùng ở đâu (search giá trị
hoặc tên biến/hằng chứa nó), môi trường (prod/staging).

**Host**: category; ai gọi (search hostname); có endpoint nào chỉ đi tới host đó; staging/
internal lộ trong bundle prod.

**Route**: guard; endpoint mà component của route gọi; route admin có trong bundle role thấp
(→ lộ chức năng, kiểm endpoint phía sau).

**Lib**: tên + version → người tự tra CVE; ghi chỗ dùng hàm nguy hiểm của lib nếu thấy
(`$.html`, `_.template`, `marked` không sanitize…).

## D. Công thức search (lần theo code)

Mỗi `…` là một pattern dán thẳng vào `search_asset` (`|` là phép hoặc của regex).

- **Nơi dùng một path:** `rest/products/search` (đoạn literal, bỏ `{}`)
- **Hằng chứa path (React CRA):** `GET_ORDER_BY_ID` → rồi `sg\.GET_ORDER_BY_ID` để thấy lời gọi
- **Service Angular của endpoint:** `` host=this\.hostServer\+`/api/Users` `` → rồi tên method trong class
- **Base URL / environment:** `(?i)(hostServer|baseUrl|apiUrl|API_URL|baseURL)\s*[:=]`
- **Gắn auth header:** `(?i)authorization` · `Bearer` · `(?i)interceptor` · `headers\.set\(`
- **Token lưu ở đâu:** `localStorage\.(get|set)Item\(` · `sessionStorage` · `document\.cookie`
- **Guard route:** `canActivate:\[[^\]]*\]` · `(?i)requiresAuth` · `(?i)isAdmin` · `role\s*===?`
- **Kiểm role trong code:** `(?i)(role|roles)\s*(===?|\.includes\()` · `(?i)hasRole|isAdmin|isStaff`
- **Feature flag:** `(?i)feature[_-]?flag|isEnabled\(|enable[A-Z]\w+\s*:`
- **Debug/dev:** `(?i)debug\s*[:=]\s*true|isDev|NODE_ENV|devMode`
- **Body được dựng:** `JSON\.stringify\(\{` · `\.(post|put|patch)\(` gần endpoint (dùng `asset` + `context` 300)
- **GraphQL:** `(?i)(query|mutation)\s+\w+\s*[({]` · `__typename` · `graphql`
- **WebSocket:** `new WebSocket\(` · `(?i)socket\.io|io\(`

## E. Mở rộng — lỗi phía client (bước 5)

- **DOM XSS:** `innerHTML\s*=` · `outerHTML` · `insertAdjacentHTML` · `document\.write` · `bypassSecurityTrust\w+` · `dangerouslySetInnerHTML` · `v-html` · `\$\(.*\)\.html\(` — *cần chứng minh:* nguồn: `location`, `URLSearchParams`, `postMessage`, response API, `localStorage` → tới sink, không sanitize (`DOMPurify`?)
- **Thực thi động:** `eval\(` · `new Function\(` · `setTimeout\(\s*[^f(]` (chuỗi) — *cần chứng minh:* dữ liệu ngoài vào
- **postMessage:** `addEventListener\(\s*["'\x60]message` · `onmessage` · `postMessage\(` — *cần chứng minh:* handler có kiểm `event.origin` không; `postMessage(x, "*")` gửi dữ liệu nhạy cảm
- **Open redirect:** `location\.(href|assign|replace)\s*[=(]` · `window\.open\(` — *cần chứng minh:* giá trị từ query/param (`returnUrl`, `next`, `redirect`) không kiểm
- **Token storage:** `localStorage\.setItem\(\s*["'\x60](token|jwt|auth)` — *cần chứng minh:* token dài hạn trong localStorage (+ XSS = chiếm phiên)
- **JSONP / script động:** `callback=` · `createElement\(["'\x60]script` + `\.src\s*=` — *cần chứng minh:* src từ dữ liệu ngoài
- **Prototype pollution:** `__proto__` · `constructor\.prototype` · merge/extend sâu tự viết — *cần chứng minh:* key từ JSON/query vào merge
- **Lộ thông tin:** `(?i)console\.(log|debug)\(.*(token|password|secret)` · comment `TODO|FIXME|HACK` gần auth — *cần chứng minh:* —
- **Client-side auth:** `(?i)if\s*\(.*(isAdmin|role).*\)` quanh render nút/route — *cần chứng minh:* chỉ ẩn UI → kiểm endpoint phía sau (quay về lõi)

Mọi dòng trên chỉ là **ứng viên**; ghi "sink có, nguồn chưa kiểm soát được" khi chưa nối được
source → sink.

## F. Công thức săn bỏ sót (bước 4b)

Mỗi dòng là một `search_asset` (RE2). Kết quả → tra `list_entities(..., all=true)`; không có → thẻ đề xuất rule.

| Tìm gì | `kind` | pattern |
|---|---|---|
| Path API trong chuỗi bất kỳ | js | `["'`](/?(api|rest|v[0-9]+|graphql|gql|internal|admin|service|svc)/[A-Za-z0-9_{}$./-]*)` |
| URL tuyệt đối | js | `https?://[A-Za-z0-9.-]+(:[0-9]+)?/[^"'`\s]*` |
| Lời gọi HTTP | js | `\b(fetch|axios(\.[a-z]+)?|\$\.(ajax|get|post|getJSON)|\.open\(\s*["'][A-Z]+["']|new\s+XMLHttpRequest|\.(get|post|put|patch|delete)\()` |
| WebSocket / SSE / beacon | js | `new\s+(WebSocket|EventSource)\(|sendBeacon\(|io\(\s*["'`]` |
| GraphQL op | js | `\b(query|mutation|subscription)\s+[A-Za-z_][A-Za-z0-9_]*\s*[({]` |
| Base URL / env | js | `(?i)(baseURL|baseUrl|apiUrl|api_url|apiBase|API_ROOT|endpoint|serverUrl|backendUrl)\s*[:=]` |
| Path ghép mảng | js | `\[[^\]]{0,120}\]\.join\(["']/["']\)` |
| Secret tiền tố biết trước | js | `(AKIA|ASIA)[A-Z0-9]{16}|sk_(live|test)_[A-Za-z0-9]{10,}|pk_(live|test)_|rk_live_|xox[abprs]-|gh[pousr]_[A-Za-z0-9]{20,}|AIza[0-9A-Za-z_-]{35}|hooks\.slack\.com/services/|https://[a-f0-9]{32}@[a-z0-9.]*sentry\.io|eyJ[A-Za-z0-9_-]{10,}\.eyJ` |
| Khoá/biến nghe như secret | js | `(?i)(secret|private[_-]?key|client[_-]?secret|api[_-]?key|access[_-]?token|password)["']?\s*[:=]\s*["'][^"']{8,}` |
| Host nội bộ/staging/bucket | js | `(?i)[a-z0-9.-]*(internal|intranet|corp|staging|stage|dev|uat|qa|sandbox|preprod)[a-z0-9.-]*\.[a-z]{2,}|[a-z0-9.-]+\.s3[.-][a-z0-9.-]*amazonaws\.com|storage\.googleapis\.com/[a-z0-9._-]+` |
| Route client | js | `(?i)path\s*:\s*["'`][^"'`]*["'`]` |
| Param trong request thật | request | `(?m)^[A-Z]+ [^ ]*\?` (rồi so tên query với param của endpoint) |
| Header tuỳ biến | request | `(?mi)^x-[a-z0-9-]+:` |

Khi một công thức trả quá nhiều (`total_capped`), thu hẹp theo file (`asset=`) hoặc thêm tiền tố path thật đã thấy.
