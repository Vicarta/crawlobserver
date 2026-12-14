# CrawlObserver: каталог функціональності

Актуальність: 2026-12-08.

Цей файл є канонічним каталогом фактично реалізованої функціональності
CrawlObserver. Він описує можливості продукту на рівні користувацьких сценаріїв,
API, crawler engine, аналітики та експлуатації.

## Правило підтримки документа

- Кожна зміна, яка додає, змінює або видаляє функціональність, повинна в тому
  самому наборі змін оновлювати цей файл.
- Це стосується UI, API, CLI, crawler/fetcher/parser/renderer, звітів,
  інтеграцій, моделей даних, доступу, deployment та operational tooling.
- Внутрішній рефакторинг без зміни поведінки не потребує оновлення каталогу.
- Не описувати заплановані можливості як реалізовані. Майбутні роботи належать
  до `.planning/`, а не до цього документа.

## 1. Призначення продукту

CrawlObserver - система для технічного SEO-аудиту, регулярного моніторингу
сайтів і аналізу внутрішнього посилального графа. Продукт поєднує crawler,
ClickHouse-сховище, вебінтерфейс, REST API, CLI та desktop GUI.

Основні аудиторії:

- SEO-фахівці та SEO-команди;
- власники і технічні команди сайтів;
- агентства, що ведуть кілька проєктів;
- зовнішні агенти й автоматизації, які читають crawl data через API;
- адміністратори приватного self-hosted deployment.

## 2. Ролі, автентифікація та доступ

- Basic Auth для сумісного адміністративного доступу.
- Passwordless login для локальних користувачів: одноразовий шестизначний код,
  надісланий на підтверджену email-адресу через Resend, чинний 15 хвилин.
- Поле login code перевіряє рівно шість ASCII-цифр у браузері, зберігаючи
  початкові нулі. Валідний формат допускає звичайне надсилання форми;
  справжність, строк дії та одноразовість коду перевіряє сервер.
- Успішний login або прийняття запрошення створює HttpOnly cookie-сесію на 14
  днів; старий інтерактивний username/password endpoint і UI видалені одразу,
  без перехідного password fallback.
- Наявних користувачів мігрує адміністратор: призначає email і надсилає
  одноразове запрошення, чинне сім днів. User ID, роль, призначення проєктів,
  активні cookie-сесії та API keys зберігаються без змін.
- Resend API key і verified sender використовуються лише server-side та не
  передаються frontend.
- Ролі `admin` і `viewer`.
- Призначення користувачів на конкретні проєкти.
- Проєктна ізоляція списків проєктів, crawl sessions і session data.
- General API keys для адміністративних та cross-project операцій.
- `CRAWLOBSERVER_API_KEY` Growth Core залишається general ключем із навмисним
  agency-wide full access; його не слід трактувати як project-scoped ключ.
- Project API keys для обмеженого read-only доступу до одного проєкту.
- Read-only project keys не можуть запускати повторний розбір ресурсів, custom
  tests, extractions чи interlinking simulations; вузький targeted rescan
  доступний лише окремому project key з capability `targeted_rescan`.
- Rulesets, extractor sets, application logs та backups є system-wide
  ресурсами: їхній перегляд і керування потребують full-access credentials,
  а не project-scoped read-only key.
- Read-only project keys зберігають доступ до дозволених session і project
  reads, зокрема власних crawl results; session/project boundaries перевіряє
  сервер.
- Project-bound targeted rescan API використовує окремий Project API key із
  privileged capability `targeted_rescan`; evidence-only Project API keys не
  отримують write access.
- Створення, перегляд і відкликання API keys через UI та API; для Project key
  UI дозволяє явно обрати read-only access або вузьку capability
  `targeted_rescan` і показує її у списку ключів.
- Керування email-адресами, ролями, призначеннями проєктів і запрошеннями
  користувачів через адміністративний UI та API.
- Rate limiting для загальних і authentication endpoints.
- Public health, theme, setup status та login endpoints; інші API маршрути
  проходять authentication/authorization middleware.
- Відомі API endpoints повертають typed JSON; authenticated GET до невідомого
  `/api` path завершується `404 application/json` і ніколи не маскується SPA
  документом. Authentication failure для API повертається як `401
  application/json`, тоді як browser routes зберігають SPA history fallback.

## 3. Проєкти та сесії

### Проєкти

- Створення, перейменування і видалення проєктів.
- Видалення проєкту окремо або разом із його crawl sessions.
- Прив’язування, відв’язування та batch assignment сесій до проєктів.
- Список unassigned sessions із загальною кількістю, session label/status і
  датою запуску для розрізнення історичних, verification та звичайних crawl.
- Лічильники сторінок проєктів у sidebar.
- Проєктні вкладки: Sessions, Search Console, Daily Delta, Quality, Settings та
  підключені SEO data providers.
- Project Current Snapshot і Current Baseline Snapshot з прямою навігацією.

### Crawl sessions

- Створення нового crawl з одним або кількома seed URL.
- Вибраний проєкт перевіряється сервером до створення crawl session; невідомий
  `project_id` відхиляється, а порожнє значення нормалізується як unassigned.
- Live progress через Server-Sent Events.
- Статуси queued, running, completed, failed і stopped.
- Явні причини зупинки, зокрема manual stop та interruption by restart.
- Зупинка активного crawl.
- Project-bound targeted rescan перевіряє project/session binding і точний
  allowed origin за canonical seed URL сесії до будь-якої mutation. Запит
  обмежений 200 absolute HTTP(S) URL, вимагає `Idempotency-Key`, а durable
  SQLite ledger повертає той самий audit result для ідентичного retry та
  відхиляє повторне використання ключа з іншим payload. Новий route приймає
  лише project API key з capability `targeted_rescan`, жорстко звіряє його
  `project_id` з path і не розширює права evidence-only project keys;
  general/admin доступ збережений тільки для legacy session-only route.
- Targeted-rescan receipt є audit receipt, а не підтвердженням публікації.
  Post-rescan verification окремим project read key спочатку читає trusted
  Current Snapshot і вимагає, щоб `current_session_id` дорівнював
  `receipt.session_id`, читає саме цю terminal session через session GET, а
  потім перевіряє exact URL та свіжий `CrawledAt` у page detail. Targeted
  rescan змінює наявну session in place і сам не створює та не промотує новий
  trusted snapshot. Mismatch, stale, untrusted і malformed результати fail
  closed як not verified; контракт зафіксований versioned executable fixture
  та real-handler integration test.
- Resume незавершеної сесії з попередніми параметрами.
- Якщо параметри Resume змінені, UI вимагає підтвердити Full Recrawl.
- Retry failed pages за status code без видалення попереднього результату: він
  лишається доступним до запису нового результату, а незбережена повторна спроба
  його не прибирає.
- Rescan вибраних сторінок у наявній сесії.
- Перейменування session label.
- Видалення окремої сесії та очищення unassigned sessions.
- Порівняння двох сесій за stats, pages і links.
- Export та import повної сесії.
- Import crawl data з CSV.
- Retention policy для кількості неактивних сесій на проєкт.
- Terminal session status публікується після recompute depth, Internal PageRank
  і near-duplicate analytics, щоб downstream quality gates читали завершені
  derived metrics.
- Depth і PageRank записують session-scoped `FINAL` rows через синхронний
  `INSERT ... SELECT * REPLACE`, не створюючи й не очікуючи сторонні queued
  mutations у `pages`; глибина змінює лише `depth`/`found_on`, а PageRank
  зберігає початковий `crawled_at`. PageRank отримує окремий обмежений context
  після count/depth; їхній таймаут не витрачає його бюджет. Durable finalized
  evidence залишається обов'язковим для успішної фіналізації; помилки
  фіналізації PageRank для незупинених crawl завершуються як
  `completed_with_errors`, тоді як фактичний stopped status зберігається як
  `stopped`.
- Session list/detail API додає response-only `effective_origin` та
  `effective_origin_state`; Daily Delta також може додати
  `effective_origin_others`. `proven` походить лише з durable launched-request
  і final-response evidence для кожного фактично запущеного URL. Для Daily
  Delta основний origin доводиться response для первинного raw seed origin;
  інші origin показуються лише для того самого registered domain із
  узгодженою scheme або явним redirect evidence. Неоднозначне, неповне чи
  стороннє свідчення не обирається за більшістю. Стани
  `unavailable`/`ambiguous` ніколи не виводять origin із raw seed, canonical,
  sitemap, DNS або config. Exact raw `SeedURLs` залишаються незмінною audit
  provenance; Project Sessions показує proven main origin, розгортуваний список
  інших proven origins і окремо підписаний raw seed.

## 4. Налаштування crawl

- Максимальна кількість сторінок і максимальна глибина.
- Кількість workers і delay між запитами.
- Scope: exact host, registrable domain або subdirectory.
- Один або кілька seed URL.
- Збереження HTML сторінок у стиснутому вигляді.
- Отримання sitemap та окремий sitemap-only crawl mode.
- Нові Full Crawl ставлять у frontier придатні sitemap URL навіть без inbound
  links; діють scope, excludes, robots, MaxPages, MaxDepth і DiscoveryBudget.
  Daily Delta, звичайні resume/retry/rescan та вимкнене отримання sitemap не
  змінюють свій режим.
- Дотримання `robots.txt` або явне admin-controlled ігнорування.
- URL exclude patterns; посилання зберігаються навіть тоді, коли target не
  допускається до crawl.
- Перевірка зовнішніх посилань і окрема кількість external-link workers.
- Перевірка page resources: CSS, JavaScript, fonts, icons та images.
- Вибір User-Agent із presets для Googlebot, Bingbot, Chrome або custom value.
- TLS fingerprint profiles для browser-like network identity.
- Source IP binding та IPv4-only режим із попередньою перевіркою outbound IP.
- SSRF protection і блокування private/reserved IP за замовчуванням.
- HTTP timeout та максимальний розмір response body.
- Обмеження concurrent sessions, workers і frontier size.
- Retry policy з max retries, exponential backoff, consecutive-failure та
  global-error-rate guards.
- Optional extractor set, який запускається разом із crawl.

## 5. Fetching, frontier і crawl safety

- Concurrent fetch workers і thread-safe priority frontier.
- URL normalization та deduplication.
- Per-host queues, crawl delay і robots caching.
- Redirect tracking із hop-by-hop chain та final URL.
- HTTP status, response headers, content type/encoding, body size, fetch time та
  crawl timestamp.
- Conditional handling для transient failures і bounded retries.
- TLS profile selection і safe DNS dialing із захистом від DNS rebinding.
- robots.txt discovery, persistence та URL access testing.
- Sitemap index/urlset discovery, recursive traversal і raw `<loc>` evidence.
- Page depth та `found_on` calculation із подальшим graph recomputation.
- Daily Delta має незалежний exact discovery budget: planned candidates не
  витрачають його; лише успішне унікальне додавання static або rendered URL до
  frontier витрачає одну одиницю. Значення `0` вимикає link discovery, тоді як
  seeds і retries продовжують запускатися.
- Контрольована зупинка при crawl cancellation, process shutdown або критичних
  storage failures.
- Exposed progress, audit data, retry counters і recent status timeline.

## 6. JavaScript rendering

- Chromium-based rendering modes: off, auto і always.
- Detection сторінок, яким потрібен JavaScript rendering.
- Конфігуровані render workers і per-page timeout.
- Optional blocking images/fonts під час rendering.
- Per-origin render serialization, щоб паралельні SPA routes одного origin не
  змішували title, metadata або DOM state.
- Rendered DOM є authoritative source для SEO metadata, headings, content
  metrics, canonical, duplicate detection та link graph.
- Static response values зберігаються окремо для діагностики.
- Порівняння Static vs Rendered для title, meta description, H1, canonical,
  content, links, images і structured data.
- Render duration та render error per page.
- Optional discovery/following links, створених JavaScript.

## 7. Page signals і парсинг

Для кожної сторінки система зберігає та аналізує:

- original URL, final URL, status code і redirect chain;
- content type, encoding, body size, response headers і response time;
- title, Unicode-aware length, meta description, meta keywords;
- meta robots, X-Robots-Tag, canonical і self-canonical state;
- indexability та конкретну причину non-indexable state;
- H1-H6 і повний heading outline у document order;
- language, hreflang entries та hreflang validation;
- Open Graph title, description та image;
- schema.org / JSON-LD types, validation errors і warnings;
- word count і content hash;
- page-created та page-modified dates, коли їх можна надійно витягнути;
- images count та images without alt;
- internal/external outgoing links, anchors, rel, HTML tag і DOM location;
- incoming internal link count, depth і Internal PageRank;
- HTML body, якщо ввімкнене зберігання HTML;
- static/rendered variants і change flags для JavaScript-rendered pages;
- Core Web Vitals Lab measurements, якщо їх увімкнено.

## 8. URL provenance і діагностика сторінки

URL Detail містить:

- status, content type, size, response time, depth, PageRank і crawl time;
- response headers;
- SEO, Open Graph, headings hierarchy та structured data;
- технічне спостереження JSON-LD/Microdata окремо від наявних field checks;
- content і link metrics;
- JS Rendering та Static vs Rendered comparison;
- Core Web Vitals Lab data;
- outbound links, inbound links та backlinks;
- stored HTML preview, якщо HTML доступний;
- GSC ranking keywords для конкретної сторінки.

Блок `URL discovered from` завжди показується перед GSC і пояснює, чому URL
присутній у crawl:

- direct internal referrer;
- internal referrer через redirect alias;
- source page, original target, anchor, rel, tag і DOM location;
- sitemap URL і raw `<loc>`;
- crawl seed;
- Daily Delta candidate sources;
- retained `found_on` evidence;
- explicit unavailable state для legacy rows без достатньої provenance.

Pages і URL Detail використовують спільну source classification, тому final URL
після redirect не повинен помилково виглядати orphan URL.

## 9. Reports

### Overview

- Total pages, internal/external links і unique external domains.
- Error count, average response time, pages per second, duration і max depth.
- Status-code distribution і деталізація 2xx/3xx/4xx/5xx/connection errors.
- Retry та fetch-error statistics.
- Crawl depth distribution.
- Top pages by Internal PageRank.
- Full і recent status timeline.

### Content

- Missing, short, long і duplicate titles.
- Shared rendered/static metadata warnings.
- Missing, short і long meta descriptions.
- Missing або multiple H1.
- Content length distribution.
- Image totals, images without alt і affected pages.
- Drilldowns із report cards у відфільтровані Pages views.

### Technical

- Indexable/non-indexable pages і reason distribution.
- Self, other і missing canonicals.
- Redirect pages, long redirect chains і error pages.
- Soft 404 та shared rendered metadata shell findings.
- Response-time і content-type distributions.
- Crawl status timelines і retry/fetch-error diagnostics.
- Compact Core Web Vitals summary із переходом у повний CWV report.

### Links

- Internal та external link totals.
- Pages without outlinks, pages with excessive outlinks і broken internal links.
- Dofollow/nofollow distribution.
- Top external domains і anchors.

### Structure

- URL directory distribution.
- Crawl depth distribution.
- Orphan-page count.

### Sitemaps

- Reports → Sitemaps розрізняє знайдені HTML-сторінки, прямі `404/410`, редиректи,
  інші помилки та URL без результату сканування. Для редиректу видно початковий і
  кінцевий HTTP-статуси. Попередні спостереження не вважаються свіжою перевіркою.
- Сторінки поза sitemap розділені на придатні для додавання, очікувані винятки
  та випадки без достатніх збережених доказів. Є фільтровані списки й CSV.
- Перевірка `<lastmod>` відрізняє відсутні, некоректні, майбутні й суперечливі
  значення; порівнює валідну дату з джерелом дати сторінки, не вважаючи жодну
  з дат остаточним доказом зміни. Історична метрика `sitemap_only` не змінена.

### International

- Structured-data type distribution.
- Language distribution.
- Hreflang та HTML language coverage.

### Core Web Vitals / Lab data

- Окремий report після International і summary у Technical report.
- Page-level LCP, CLS та TTFB.
- Good, Needs Improvement і Poor ratings per metric та overall.
- Eligible, measured, unmeasured і rating summary counts.
- Rating filter, sorting, pagination та URL Detail navigation.
- Це lab data конкретного crawl, а не Chrome UX Report field data.

### Structured Data

- Report після Core Web Vitals із session-wide summary та фільтрами за status,
  форматом і фактично виявленим vocabulary type.
- URL rows переходять у URL Detail; список показує origin спостереження,
  format, типи, кількість JSON-LD entities і обмежений preview diagnostics.
- JSON-LD перевіряється на синтаксис; Microdata показується як detection-only.
  Coverage позначає, що саме було перевірено, а status не означає Schema.org
  conformance чи eligibility у пошукових системах. `no_markup` означає, що не
  виявлено JSON-LD або Microdata; RDFa не перевіряється.
- Нерозпізнаний format залишається `not_checked`, а не `clean`.
- Історичні сторінки без нового технічного спостереження лишаються
  `not_checked`; legacy heuristic types не переходять у технічний звіт чи нову
  колонку. Обрізаний HTML позначається як неповне спостереження.
- JSON-LD entities є typed detections без розгортання `@context` чи resolution
  графа за `@id`; лічильник не включає Microdata detections.

## 10. Pages explorer

Views:

- All pages і HTML pages;
- Titles, Meta, H1/H2, Images;
- Issues;
- Indexability;
- Response;
- Redirects;
- Near Duplicates;
- Hreflang validation;
- URL Patterns, Parameters, Directories і Hosts.

Можливості таблиць:

- server-side filtering, sorting і pagination;
- unified literal search через URL, title, meta description і текст зі stored
  HTML; literal query є case-insensitive substring, а regex mode підтримує
  case-sensitive RE2 expressions і повертає `400` для некоректного шаблону;
- пошук у тексті доступний лише для сесій із збереженим HTML (`store_html`);
- Pages показує «Searching…», поки очікує відповідь на запит пошуку;
- `!value` syntax для exclusion у text filters;
- persisted resizable columns;
- overflow tooltips для довгих URL і titles;
- Schema Type у Pages → All / HTML показує фактично виявлені vocabulary types;
  історичні legacy heuristic values зберігаються лише в legacy field/endpoint.
- перехід у URL Detail та відкриття URL у браузері;
- перегляд stored HTML;
- CSV export відфільтрованого набору;
- selection і export selected rows для selectable tables;
- У Pages → All / HTML прапорець у заголовку обирає або знімає вибір усіх
  рядків поточної сторінки результатів, не змінюючи вибір на інших сторінках;
- admin rescan та delete selected pages;
- ручний recompute depth, PageRank, near duplicates і hreflang validation.

Generic Issues включають soft 404, duplicated rendered titles/static metadata та
shared rendered metadata shell diagnostics без site-specific правил.

## 11. Directives і sitemap tools

- Перегляд robots.txt для всіх crawled hosts.
- Перегляд status і raw robots content.
- Тест доступності конкретного URL за поточними directives.
- Симуляція альтернативного robots.txt без зміни сайту.
- Sitemap tree з index/urlset relationships.
- Перегляд URL і metadata sitemap entries.
- Coverage views: sitemap only, in both і crawl only.
- Fresh sitemap observations для Daily Delta з declared/fetched roots, counts,
  added/removed URLs, warnings та raw evidence.

## 12. Resources

- Summary resource checks за типом і status.
- URL-level список CSS, JavaScript, fonts, icons та images.
- Internal/external classification.
- Status-code, redirect і error diagnostics.
- Filtering, sorting, pagination та CSV export.
- Reparse resources із stored HTML для сумісних historical sessions.

## 13. Links, external checks і backlinks

### Internal links

- Один рядок на source-target edge.
- Source, target, anchor і tag.
- Опційний пілот `crawler.store_link_position` зберігає XPath, семантичну
  область (landmark), глибину, порядок у документі та підпис блоку для перших
  1 000 посилань на сторінці. Ліміт не обрізає граф і не змінює PageRank.
- API-запит на запуск сесії може передати `store_link_position` як per-run
  перевизначення; відсутнє поле зберігає поточне значення конфігурації. Такий
  override не змінює process default і не переноситься у згенерований Delta-запит.
- Links → Internal показує landmark і XPath; URL Detail показує landmark
  із XPath у підказці. Метадані зберігаються в Daily Delta та Current Snapshot.
  Пілот вимкнено за замовчуванням; історичні сесії не перераховуються.
- Filtering, sorting, pagination, URL Detail navigation та CSV export.

### External links

- Raw outbound links із source URL, external target, anchor, rel, tag та
  location.
- Окремі URL checks і domain summaries.
- URL check rows include source-page depth і PageRank із поточного стану сторінки.
- Status, redirect та expired-domain diagnostics.
- Current Snapshot використовує фактичні materialized raw graph edges.

### Backlinks та authority

- Optional provider-backed backlink view.
- Source/target URLs, anchors, Trust Flow та topical data, коли provider це
  повертає.
- Session authority summary для прив’язаного проєкту.

## 14. Internal PageRank

- In-memory PageRank calculation для internal graph.
- Damping, convergence і normalized logarithmic score 0-100.
- External links та nofollow/sponsored/UGC враховуються як dilution.
- Nofollow/sponsored/UGC не передають rank.
- Self-links виключаються.
- Redirect targets консолідуються з hop loss; canonical consolidation не має
  redirect penalty.
- Optional inclusion/exclusion footer links за DOM location/selectors.
- Views: Top pages, Directory/treemap, Distribution і paginated Table.
- Weighted PageRank view.
- Quality Gate, distribution, treemap, top pages і weighted reports працюють з
  одним versioned eligible-page predicate та exact evidence revision.
- PageRank evidence зберігає attempt/event sequence, source, algorithm/options,
  predicate version, graph/rank fingerprints і eligible/positive/zero counts.
- Звіти fail-closed, якщо найновіша спроба `started`/`failed`, predicate
  застарів або FINAL page population/revision/fingerprint не відповідає evidence.
- Static і JavaScript-rendered crawl публікують terminal status та закривають
  `Done` лише після durable finalized PageRank evidence; failure завершується як
  `completed_with_errors`.
- Manual recomputation і project-level recompute status.
- Automatic recomputation після graph-changing Current Snapshot updates та
  відповідних project settings changes.
- Єдиний versioned eligibility predicate `pagerank-eligible-v1` використовується
  для розрахунку, звітів і quality checks: HTML 2xx без followed redirect та з
  порожнім або self canonical; `noindex` не виключає сторінку з graph.
- Кожна спроба розрахунку має append-only evidence зі станом `started`,
  `finalized` або `failed`, джерелом, версіями алгоритму/predicate, fingerprint
  graph/rank та кількістю eligible/positive/zero сторінок.
- `finalized` публікується лише після `FINAL`-перевірки записаної PageRank
  revision; новіша pending/failed evidence закриває доступ до старої finalized
  revision для downstream trust decisions.
- Історичній завершеній сесії можна детерміновано додати
  `observed_existing` evidence після подвійної read-only перевірки наявних rank;
  це не запускає PageRank recompute і не змінює сторінки сесії.

## 15. Interlinking і PageRank Lab

- TF-IDF-based пошук internal-link opportunities.
- Opportunity і cannibalization categories.
- Sorting, filtering, pagination, row selection і selected CSV export.
- Симуляція додавання запропонованих links.
- Import virtual links для simulation.
- Збереження і перегляд simulation history/results.
- PageRank impact before/after/diff.
- Окрема PageRank Lab працює з Current Snapshot проєкту.
- Симуляція як додавання, так і видалення existing links.
- Validation того, що link, який видаляється, існує у graph.
- Focused impact для безпосередньо affected pages і повна paginated results table.

## 16. Near duplicates, hreflang і URL structure

- SimHash/content-hash based near-duplicate detection.
- Manual recomputation content hashes для historical data.
- Hreflang validation і validation rerun.
- URL pattern aggregation.
- Query-parameter inventory.
- Directory і host aggregation.
- Redirect-page analysis.

## 17. Custom tests і custom extraction

### Custom tests

- CRUD rulesets.
- Правила з configurable conditions і severity.
- Запуск ruleset проти вибраної crawl session.
- Перегляд результатів у Tools > Tests.

### Extraction

- CRUD extractor sets.
- Запуск extraction проти stored page data.
- Використання extractor set безпосередньо під час нового crawl.
- Перегляд extraction results у Tools > Extractions.

## 18. Daily Delta Crawl

- Scheduled daily crawl у configurable time і timezone.
- Manual Run now і non-mutating Preview.
- Одноразовий operator opt-in для XPath позицій посилань: файл
  `daily-delta-xpath-<project-uuid>.pending` у каталозі SQLite state вмикає
  `store_link_position` лише для наступного scheduled Daily Delta цього проєкту.
  Перед стартом файл атомарно стає `.claimed-<session-uuid>`; після durable
  run receipt він стає постійним `.done-<session-uuid>`. Після restart claim
  без session row і receipt повертається у `.pending`, а підтверджений старт
  стає `.done`, тому opt-in не повторюється. Manual Run та інші проєкти не
  споживають маркер; однозначна помилка `StartCrawl` повертає `.pending`.
- Candidate sources: fresh sitemap, GSC, problem pages, stale pages і manual
  queue.
- Fresh sitemap refresh перед preview/run/scheduled plan.
- Explicit skip або labelled snapshot fallback, якщо sitemap refresh неуспішний.
- Candidate source counts, launch counts, deferred counts і launch limit.
- Limits для candidates, changed pages, new pages, discovery depth і runtime;
  Daily Delta використовує явний нульовий discovered-page budget, тоді як
  звичайні full crawls можуть follow internal links у межах своїх limits.
- Delta запускає лише URL із зафіксованого candidate plan (змінені сторінки та
  canaries) і не ставить знайдені на них внутрішні посилання в додаткову чергу;
  знайдені посилання залишаються доступними як evidence.
- Rate limit, retries, backoff і JS rendering для Delta.
- robots compliance, conditional GET requests з exact retained `ETag` і
  `Last-Modified` validators. Якщо server
  відповідає `304 Not Modified`, Delta зберігає raw response evidence без
  parsing/rendering/resource/extraction/link-discovery work.
- Коли `Respect robots.txt` увімкнено, robot-disallowed execution candidates
  вилучаються до sitemap і global run limits, не рахуються як deferred і не
  споживають manual queue. Raw sitemap observations та stable publication holds
  залишаються незміненими; Preview і збережений plan показують кількість,
  обмежений URL sample та candidate sources виключень.
- URL policy: canonical host, trailing slash, fragments, tracking/query params,
  allowed params та allow/block patterns.
- Confirmation policies для scope change і full recrawl.
- Пауза Delta, коли full crawl активний.
- Previous snapshot не видаляється до успішного завершення нового run.
- Candidate plan і sitemap provenance зберігаються для audit та quality gates.
- Changed-only sitemap selection compares fresh evidence with the published
  Current Snapshot safety term: only added URLs and strictly forward valid W3C
  `lastmod` values become events; raw unpublished observations only label retry
  provenance and cannot consume a pending event.
- Sitemap selection prioritizes all evidence-backed changed events, then samples
  at most 10% of the remaining unchanged sitemap URLs as deterministic rotating
  canaries, bounded by the configured canary maximum; the existing changed/new
  limits and `max_candidates_per_run` remain configurable safety ceilings rather
  than daily targets. Event/canary/deferred
  counts, rotation epoch, selector revision, published/raw observation lineage,
  selection completeness, and per-URL source remain durable Delta plan audit
  evidence; legacy plans explicitly retain absent selection provenance. Existing
  project maximums remain unchanged. Canaries fill remaining capacity
  after changed, manual, and problem candidates instead of displacing them;
  changed-event, maximum canary, and global candidate limits are editable in
  Daily Delta.
- Selector v3 retains the v2 rule that can suppress only an exact redundant
  refetch after two distinct
  completed fresh raw observations for the same project prove the same normalized
  URL, valid `lastmod`, terminal page evidence, and equal nonzero content hash.
  This is read-only execution evidence: it records proof-pair lineage/digest,
  stable versus actionable published differences, and keeps Current Snapshot
  sitemap publication explicitly held. Missing, invalid, changed, or zero-hash
  evidence remains actionable; the first bulk change is never auto-acknowledged.
  Saved candidate limits remain upper safety ceilings, not a 50-80 URL target:
  a genuine site-wide change can schedule most or all affected pages up to those
  ceilings, regardless of cohort size.

### Автоматичний Full Crawl за локальним підтвердженням

Можливість вимкнена за замовчуванням і не має UI чи публічного API. Для
початкового ввімкнення створюйте каталог лише для проєкту DI, після завершення
активної сесії `ca3eed4e`. Production-каталог стану: `/var/lib/crawlobserver`;
код застосунку не створює файли активації або подій. Автоматичного джерела
сигналів наразі немає; події публікує лише окремий довірений локальний producer
за підтвердженим operator evidence.

- Ввімкнення: локальний оператор створює
  `full-recrawl/<project-uuid>/.enabled` з UTC timestamp у RFC3339. Подія
  `full-recrawl/<project-uuid>/<event-uuid>.json` обробляється лише коли
  `observed_at` не старший за 24 години й не передує timestamp активації
  (допуск майбутнього часу — 5 хвилин). Це відсікає старі перевірені міграції
  й не запускає їх заднім числом.
- UUID у назві файлу має бути канонічним і збігатися з `event_id`; `project_id`
  має збігатися з каталогом проєкту. Файл має бути звичайним JSON-файлом до
  64 KiB. Невідомі поля відхиляються. `evidence_ref` обов'язковий і має
  посилатися на аудитований тикет, звіт або інше підтвердження.
- Дозволені лише причини `missing_trusted_baseline`, `scope_changed`,
  `structure_changed`, `url_migration`, `sitewide_collection_change`,
  `delta_coverage_gap`. Причина — явне твердження оператора, а не висновок із
  sitemap counts/`lastmod`, 5xx, PageRank, одного Quality Gate failure чи віку
  попереднього обходу.
- Для `missing_trusted_baseline` оператор задає `profile: "server_default"`,
  актуальні `seeds` і `crawl_scope`; `expected_baseline_session_id` та
  `expected_content_watermark_session_id` не задаються. Перед стартом система
  окремо перевіряє, що Current Snapshot
  відсутній і запит довіреного повного обходу справді не знайшов baseline.
  Помилка читання або наявний, але неповний baseline не означають його
  відсутність.
- Для інших причин `expected_baseline_session_id` має називати поточну сесію
  Current Snapshot, а `expected_content_watermark_session_id` — точний ID його
  content watermark. Система повторно перевіряє обидва ID, що snapshot досі
  поточний і прив'язаний до довіреного повного обходу того самого проєкту, а
  `observed_at` є новішим за content watermark цього знімка. ID і час watermark
  також мають збігатися між snapshot та його валідованою lineage. `scope_changed`
  вимагає нові `seeds` та `crawl_scope`; `url_migration` — підтверджені нові
  `seeds`; `sitewide_collection_change` — хоча б один явний параметр
  `collection` (`store_html`, `store_link_position`, `measure_cwv`,
  `follow_js_links`, `js_render_mode`, `extractor_set_id`). Для нових seed URL
  приймаються лише абсолютні HTTP(S) адреси без userinfo та fragment.
- Планувальник перевіряє події перед Daily Delta для кожного проєкту з
  увімкненим Daily Delta. Якщо проєкт має активну чи поставлену в чергу сесію,
  або перевірка сховища завершується помилкою, подія чекає наступного тика;
  помилка не трактується як відсутність baseline. Після старту Full Crawl
  Daily Delta у цьому ж тику не запускається. Якщо немає актуальної валідної
  події, звичайний розклад Daily Delta працює без змін. Уже наявний, невідомий
  або пошкоджений receipt і залишений `.guard` блокують повторний автоматичний
  старт, але не блокують звичайний Daily Delta.
- Full Crawl запускається з новим зарезервованим ID, seed URL та збереженою
  конфігурацією вихідного довіреного обходу; він повторно отримує sitemap,
  очищає Delta plan/ліміти та використовує звичайні quality gates. Попередній
  Current Snapshot лишається незмінним до штатної публікації довіреного
  результату.
- До `StartCrawl` атомарно створюється одноразовий receipt
  `<event-uuid>.receipt.json` та O_EXCL guard `.guard`. Receipt фіксує причину,
  доказ, очікуваний baseline, поточний Current Snapshot, джерельну довірену
  сесію, зарезервований або повернутий ID запуску, деталі та час оновлення;
  стан може бути `starting`, `started`, `queued`, `start_failed`,
  `start_id_mismatch`, `cancelled_before_start`, `stale_baseline`, `expired`,
  `ignored_before_enrollment` або `rejected` (invalid event/config).
  Після запису claim будь-яка помилка чи неоднозначний результат не повторюється,
  зокрема після restart. Залишений після аварії `.guard` або receipt зі станом
  `starting` вимагає ручної перевірки; не видаляйте його без підтвердження, що
  сесію не було створено.

У production host шлях `/opt/crawlobserver/app/deploy/state` змонтований як
`/var/lib/crawlobserver` у контейнері. Наприклад, enrollment marker розміщується
в `/opt/crawlobserver/app/deploy/state/full-recrawl/<DI-project-uuid>/.enabled`,
а receipt події — в
`/opt/crawlobserver/app/deploy/state/full-recrawl/<DI-project-uuid>/<event-uuid>.receipt.json`.
Каталог проєкту має режим `0700`; marker і опубліковану подію створюйте з режимом
`0600` та власником із налаштованих `APP_UID`/`APP_GID` у `deploy/.env`.

Enrollment виконується один раз після того, як **усі** активні та поставлені в
чергу сесії DI завершилися. Цей крок створює лише `.enabled`, не подію:

```sh
set -eu
cd /opt/crawlobserver/app/deploy
APP_UID="$(sed -n 's/^APP_UID=//p' .env)"
APP_GID="$(sed -n 's/^APP_GID=//p' .env)"
test -n "$APP_UID" && test -n "$APP_GID"
project_id=replace-with-canonical-di-project-uuid
dir="/opt/crawlobserver/app/deploy/state/full-recrawl/$project_id"
install -d -o "$APP_UID" -g "$APP_GID" -m 0700 "$dir"

test ! -e "$dir/.enabled"
enroll_tmp="$(mktemp "$dir/.enabled.tmp.XXXXXX")"
date -u +%Y-%m-%dT%H:%M:%S.%NZ > "$enroll_tmp"
chown "$APP_UID:$APP_GID" "$enroll_tmp"
chmod 0600 "$enroll_tmp"
mv "$enroll_tmp" "$dir/.enabled"
```

Публікуйте подію окремо, лише коли нове підтвердження щойно перевірене. Заново
прочитайте поточний Current Snapshot і його content watermark; вкажіть актуальний
Current Snapshot session ID. `observed_at` має бути фактичним часом цієї
перевірки, новішим за enrollment та watermark і не старшим за 24 години на
момент обробки. Новий `event_id` використовуйте лише один раз:

```sh
set -eu
cd /opt/crawlobserver/app/deploy
APP_UID="$(sed -n 's/^APP_UID=//p' .env)"
APP_GID="$(sed -n 's/^APP_GID=//p' .env)"
test -n "$APP_UID" && test -n "$APP_GID"
project_id=replace-with-canonical-di-project-uuid
baseline_id=replace-with-current-snapshot-session-uuid
watermark_id=replace-with-current-snapshot-content-watermark-session-uuid
dir="/opt/crawlobserver/app/deploy/state/full-recrawl/$project_id"
evidence_ref=replace-with-audited-incident-or-ticket

event_id="$(uuidgen | tr '[:upper:]' '[:lower:]')"
observed_at="$(date -u +%Y-%m-%dT%H:%M:%S.%NZ)"
test ! -e "$dir/$event_id.json"
test ! -e "$dir/$event_id.receipt.json"
event_tmp="$(mktemp "$dir/.event.XXXXXX")"
cat > "$event_tmp" <<JSON
{"event_id":"$event_id","project_id":"$project_id","reason":"structure_changed","observed_at":"$observed_at","evidence_ref":"$evidence_ref","expected_baseline_session_id":"$baseline_id","expected_content_watermark_session_id":"$watermark_id"}
JSON
chown "$APP_UID:$APP_GID" "$event_tmp"
chmod 0600 "$event_tmp"
mv "$event_tmp" "$dir/$event_id.json"
```

Не змінюйте й не видаляйте event або receipt після спроби запуску; не публікуйте
повторно ту саму подію під тим самим UUID, навіть за `start_failed`,
`start_id_mismatch` чи відсутнього receipt після аварії. Новий запуск потребує
нового підтвердженого сигналу та нового UUID. Видалення `.enabled` блокує
спроби, які ще не пройшли фінальну перевірку активації. Спроба, яка вже
пройшла цю перевірку, може записати claim і стартувати; видалення маркера
не скасовує прийнятий, поставлений у чергу чи активний обхід.
Server читає ці файли лише як дані та ніколи їх не виконує. Відсутність
enrollment marker означає, що автоматичний Full Crawl вимкнений.

- Підтверджено, що проєкт ще не має придатного довіреного повного обходу, і
  відомі актуальні seed URL, межі та конфігурація обходу. Помилка читання або
  неповні докази про наявний baseline не дорівнюють його відсутності.
- Змінено домен, піддомени, межі або структуру сайту так, що потрібне нове
  виявлення сторінок і внутрішніх посилань. Для нового домену використовуються
  підтверджені нові seed URL, а не старі адреси.
- Підтверджено міграцію URL або масове переміщення розділу. Доказом є
  перелік старих і нових URL або підтверджені правила перенаправлень.
  Кількість URL сама по собі не є критерієм.
- Для всього сайту потрібні нові дані, яких не можна відновити зі збережених
  результатів: наприклад, результати JS-рендерингу чи позиції посилань у DOM.
- Підтверджено, що Daily Delta систематично не охоплює відомий розділ:
  сторінки доступні за внутрішніми посиланнями, але джерела відбору Delta
  їх не містять. Один пропуск або невдалий запуск не достатній.

Сам по собі зсув `lastmod`, велика кількість відомих змінених URL, вік
останнього Full Crawl чи fold базового знімка, один провал Quality Gate,
відповіді 5xx або збій PageRank не запускають Full Crawl.

Для проєкту з увімкненою політикою один підтверджений факт запускає не більше
одного обходу без окремої згоди на кожен запуск. Зберігаються проєкт, причина,
посилання на доказ і ID сесії. За активного або поставленого в чергу обходу
проєкту повний обхід чекає. Старі події не запускаються заднім числом,
невдалий Quality Gate не спричиняє автоматичного повтору, а чинний Current
Snapshot зберігається до штатної публікації нового довіреного результату.

## 19. Current Snapshot

- Materialized full-site snapshot на рівні проєкту.
- Trusted full crawl стає baseline.
- Trusted Daily Delta updates fold у current state; raw Delta `304 Not Modified`
  rows лишаються audit/coverage evidence, але не overlay-ять materialized page
  або source-link evidence Current Snapshot.
- Failed/untrusted Delta не публікується.
- Raw crawl sessions залишаються audit artifacts.
- Configurable maximum retained deltas і baseline fold interval.
- Full-crawl promotion створює новий materialized snapshot; Delta overlay
  серіалізується per project і має durable content-stage/pointer recovery.
- Recalculation Internal PageRank після trusted graph update.
- Current Snapshot і Current Baseline Snapshot сумісні з session analytics API/UI.
- Кожна promotion зберігає provenance binding до конкретних quality evaluation,
  PageRank evidence, rules/evaluator і baseline revisions та власний статус.
- Full і Delta promotion мають монотонний authoritative content watermark
  `(started_at, session_id)`: повторне оцінювання історичної сесії отримує
  статус `superseded` і не може відкотити Current Snapshot до старішого crawl.
- Кожен Delta plan незмінно фіксує materialized snapshot revision, raw full
  source, content watermark та обидві quality evaluation revisions. Повторна
  оцінка застосованого Delta перевіряє ці exact journal facts, а не поточні
  quality pointers; відсутня або суперечлива lineage блокує promotion як
  `stale_delta_baseline` і вимагає нового plan.
- Delta preview/run тримає спільний per-project snapshot lock від canonical
  lineage capture до завершення всіх candidate reads, тому concurrent promotion
  не може змішати metadata однієї revision з content іншої. Admin PageRank,
  orphan cleanup та project deletion використовують той самий mutation lock;
  cleanup не відпускає його між graph delete і PageRank finalization.
- Після Delta fold raw predecessor session і важкий crawl payload видаляються,
  тому scheduler їх більше не переоцінює; exact immutable quality/PageRank
  evidence, потрібні live DeltaPlan journal lineage, залишаються доступними.
  Restart replay поточного Delta не змінює його evaluation revision або Current
  Snapshot binding.
- Unprovable pre-25.1 Current Snapshot лишається fail-closed для GET і Delta.
  Admin re-evaluate новішого trusted full crawl може відновити його без ручної
  зміни БД: storage приймає лише full self-baseline binding, залишає legacy row
  audit-only і публікує повністю доказовий v2 pointer.
- Якщо full snapshot pointer вже durable, але процес завершився до terminal
  promotion audit, retry повертає той самий canonical pointer і дописує
  `applied` для початкового promotion ID без нової evaluation чи повторного copy.
- Promotion перевіряє binding перед публікацією, відхиляє missing/pending/failed
  або stale PageRank evidence і може безпечно повторити лише незавершений крок
  promotion без повторного quality evaluation.
- `serve`, `gui`, `crawl` і `migrate` використовують process-lifetime OS lock у
  спільному state-каталозі: другий writer завершується до будь-якої міграції чи
  фонового job, а deploy/migrate спочатку проходить active-crawl safety gate.
- Current Snapshot pointer має монотонну revision; publish/readback завершується
  до cleanup старого baseline/delta state, а незавершений cleanup безпечно
  відтворюється після restart без повторного накладання Delta content.
- Read API fail-closed перевіряє не лише збережений binding, а й актуальні
  evaluator/rules, current quality revision, newest PageRank evidence і lineage
  quality-baseline сесії.
- Sitemap membership оновлюється лише після trusted fresh promotion.
- Daily Delta готує окремий знімок, перевіряє PageRank і публікує новий указівник
  лише після успішного запису. До публікації попередній знімок не змінюється.
- Одиничний 5xx не замінює раніше доступну сторінку чи її вихідні посилання.
  Окремі Daily Delta підтверджують перехід; успішна перевірка очищає очікування.
  Вихідні результати сканувань не переписуються.
- Перед будь-якою Current Snapshot mutation Delta promotion повторно звіряє
  selector revision, complete fresh observation та exact published
  `current_session_id`/snapshot revision/content watermark із plan. Stale або
  mixed lineage повертається як superseded без overlay; trusted incomplete
  selection може оновити selected pages, але залишає published sitemap term
  byte-equivalent, тож deferred events залишаються pending для наступного plan.
- Safe orphan 404 cleanup видаляє лише stale 404 із current snapshot, якщо немає
  internal inlinks і sitemap membership; raw sessions не видаляються.

## 20. Crawl Quality Trust Gate

- Session-level result: trusted, warning або untrusted, score і findings.
- Порівняння full crawl з останнім trusted full baseline.
- Full Crawl без успішно отриманих HTML-сторінок (2xx crawl status та 2xx
  ефективний фінальний status), або без доступних фінальних метрик, є untrusted
  і не може замінити Current Snapshot, навіть коли Quality Gate вимкнений.
- Coverage drop/growth thresholds.
- Full-crawl internal-link drop threshold uses distinct successful HTML
  destinations reached from successful HTML source pages; the prior raw anchor
  count remains diagnostic. New crawl configs pin the metric version, while
  historical unstamped Full evaluations retain their v2 identity.
- Growth thresholds для 404, 5xx, noindex, redirects і canonical mismatch.
- PageRank top-page overlap і zero-PageRank checks.
- Stable canary URLs з expected status, final URL, canonical, title fragment,
  minimum internal links та indexability expectations.
- Окремі Daily Delta gates для crawled/launch coverage, sitemap candidate size,
  candidate representation та 5xx share.
- Частка 5xx для Full Crawl і Daily Delta обчислюється за фінальними рядками
  ClickHouse (500–599). Неповні метрики не дозволяють публікувати знімок.
- Project Quality показує окремо 5xx, які чекають підтвердження, і підтверджені
  помилки Current Snapshot. Адміністратор налаштовує кількість незалежних
  перевірок; за замовчуванням їх дві.
- Project Settings: ліміт одночасних запитів до кожного origin, інтервал між
  запитами, поріг 5xx/таймаутів, пауза й умови відновлення. Ефективні налаштування
  фіксуються в конфігурації сесії. Підсумок навантаження доступний у Project Quality.
- Blocking gates не дозволяють bad crawl/delta змінити Current Snapshot.
- Project Quality UI для thresholds, canaries і result details.
- Quality status доступний через API для зовнішніх агентів.
- Quality evaluation та її findings зберігаються як immutable revision; окремий
  current pointer публікується лише після повного durable запису обох наборів.
- Evaluation revision детерміновано зв'язує session, PageRank evidence,
  eligibility predicate, evaluator/rules і baseline revisions; scheduler
  переоцінює при будь-якій зміні lineage, включно з покращенням або погіршенням.
- Evaluator revision залежить від типу та збереженої конфігурації сесії:
  Full без метрики-маркера зберігає v2 identity, нові Full з окремим маркером
  використовують v4 для distinct linked HTML destinations, а Daily Delta
  використовує v3 із fail-closed `stale_delta_baseline`. Старі Delta v2 verdicts
  стають stale та переходять на окрему immutable v3 evaluation, не змінюючи
  full-baseline revisions; повторний scheduler replay ідемпотентний.
- Scheduler використовує bounded fair scan, тому старі stale/missing сесії не
  блокуються новішими no-op результатами; він не виконує reconciliation, поки
  active crawl включно з PageRank finalization, а після ClickHouse memory-limit
  error (`code 241`) застосовує п'ятихвилинний backoff. Restart змінює scan
  offset детерміновано і не порушує idempotency.
- Legacy quality result і повний набір findings імпортуються в history без
  перезапису, тому попередній stale verdict залишається доступним для audit.
- Quality details показують evaluated time, evaluation/evidence revisions,
  source/status, eligible/positive/zero counts, rules/evaluator/baseline,
  stale reasons та Current Snapshot promotion status.
- Admin може синхронно й ідемпотентно переоцінити завершену сесію через API/UI
  з explicit confirmation, audit reason та optimistic revision checks; операція
  не створює crawl, не перераховує PageRank і не послаблює thresholds.
- Admin може запросити audit-only preview нової Full link-метрики через
  `POST /api/sessions/{id}/quality/re-evaluate` з `preview: true`, `confirm: true`,
  `reason`, `expected_evaluation_revision` і `expected_pagerank_evidence_revision`;
  preview історичної сесії використовує pinned evaluation, evidence і baseline revisions,
  читає саме immutable baseline generation, не публікує quality pointer, не
  створює PageRank evidence і не запускає Current Snapshot promotion. Preview
  записує лише lifecycle audit events.
- Для неавторитетного історичного Full адміністратор може явно опублікувати
  результат v4 через той самий endpoint із `publish_link_metric_only: true` та
  `confirm`, `reason` і обома expected revisions, що збігаються з поточними
  finalized evaluation та PageRank evidence. Запит взаємовиключний із preview,
  використовує pinned Full baseline і наявні thresholds, вимагає terminal inactive
  unstamped Full, відсутність новішого Full і snapshot, який уже не спирається на
  цю сесію. HTTP 200 публікує immutable quality verdict і lifecycle audit; trusted
  результат може стати comparator для майбутніх оцінок, але не змінює Current
  Snapshot, поточний Full baseline чи активний Delta. Eligibility, evidence,
  rules або revision drift, disabled Quality Gate, malformed published snapshot
  binding, відсутній snapshot, інший активний/queued Full у проєкті, новіший Full
  або eligibility drift після lock повертають HTTP 409
  `link_metric_publication_conflict` без зміни quality pointer. Некоректний body,
  відсутнє підтвердження/reason/revision або непридатний тип сесії, а також
  запит для самого active/non-terminal target на початковій перевірці повертають
  HTTP 400. Очікувана evaluation/evidence revision, що більше не збігається,
  є HTTP 409.
  Scheduler зберігає v4 provenance та pinned baseline для такої сесії, не запускає
  її snapshot promotion і не перепубліковує quality, доки сесія є джерелом або
  baseline Current Snapshot, є активний Full crawl або Quality Gate вимкнений;
  звичайний admin re-evaluate відхиляється, щоб не повертати її до історичного
  v2 evaluator.
- Після успішного re-evaluate modal і session badge перечитують authoritative
  quality, immutable history та PageRank evidence через GET; частковий POST
  result не може тимчасово приховати наявні findings. Idempotent response
  проходить той самий refresh path; 409 оновлює authoritative quality без
  success-state, а інші помилки зберігають попередній повний modal/badge state.
- Admin repair має durable `started -> applied/failed` audit lifecycle з
  монотонною sequence, redaction credential-like values і fail-closed записом
  до будь-якої quality/snapshot mutation.

## 21. Google Search Console

- OAuth connection на рівні проєкту.
- Вибір GSC property і зміна property без обов’язкового disconnect.
- Manual data fetch, progress/stop і disconnect.
- Overview metrics.
- Queries, Pages, Countries і Devices.
- Timeline із date filtering.
- URL inspection data.
- Ranking queries для конкретного URL у URL Detail.
- GSC може бути candidate source для Daily Delta.

## 22. SEO data providers

- Project-level provider connection framework.
- Реалізований SEObserver provider client.
- Secure API key connection і domain association.
- Background fetch із progress, stop, cache window та force refresh.
- Domain metrics, backlinks, referring domains, rankings, visibility history і
  top pages.
- Provider API-call log і configurable fetch limits.
- Provider data доступні через project UI, Authority/Backlinks views та REST API.
- Provider UI позначений як premium/optional і потребує чинного provider account.

## 23. Import, export і API

- REST API для проєктів, сесій, pages, links, reports, directives, resources,
  PageRank, GSC, providers, quality, Delta, custom tests, extractions і admin.
- Session-scoped `GET /api/sessions/{id}/structured-data/report` із summary,
  pagination, status/format/type filters та URL detail observation; legacy
  `GET /api/sessions/{id}/structured-data` зберігає попередній контракт.
- Readback API для current/immutable quality history і PageRank evidence, а
  також admin-only idempotent quality re-evaluation із typed conflict response.
- Versioned read-only external evidence API `GET /api/v1/projects/{projectId}/current-snapshot`,
  `GET /api/v1/projects/{projectId}/sessions/{sessionId}/quality` та
  `GET /api/v1/projects/{projectId}/sessions/{sessionId}/pagerank/evidence`.
  Використовує project/session authorization, повертає лише typed lineage,
  numeric і enum поля; відсутній або неготовий evidence має безпечний
  `not_ready` стан. Current Snapshot GET перевіряє лише вже опублікований
  binding і не імпортує, не створює та не відновлює його. OpenAPI 3.1 / JSON
  Schema: `docs/openapi/crawlobserver-v1.json`; unversioned routes не змінені.
- Health і server-info endpoints.
- Server-side pagination, filtering та sorting для великих datasets.
- Text exclusion filter через leading `!`.
- Session export/import і CSV import.
- CSV exports із Pages, Links, Resources та аналітичних tables.
- Export selected rows у Pages, Sessions та Interlinking Opportunities.
- Critical-data export для recovery.
- External-agent guide у `docs/crawlobserver-api-agent-guide.md`.

## 24. Global UI та адміністрування

- Dashboard і глобальний список crawl sessions.
- Пошук проєктів у sidebar.
- Global statistics page.
- Storage usage per session.
- Runtime system stats: memory, goroutines і GC data.
- Settings UI для crawler/server/theme/telemetry та інших config groups.
- Custom app name, logo, accent color, light/dark mode.
- First-run onboarding wizard.
- API management і user management.
- Application logs із filtering та export.
- Адміністративний operational email history у Logs із робочим станом worker,
  Resend, кількістю eligible admins та receipts за проєктом, terminal status,
  подією, адресатом і станом доставки. Історія доступна лише admin.
- Operational emails надсилаються на активні підтверджені адреси користувачів
  із роллю `admin`; поточна модель надає admin доступ до всіх проєктів, тож така
  адреса отримує повідомлення для всіх проєктів. Viewers та API keys не є
  одержувачами. Eligibility повторно перевіряється перед retry.
- Окрема email-подія надсилається для crawl execution `failed`, `crashed`,
  `completed_with_errors` і структуровано позначених не-manual `stopped`, а
  також для нових HTTP >=400, status 0 або fetch-error сторінок у terminal
  `completed` / `completed_with_errors` sessions. Manual stop не надсилає
  crawl-failure email.
- Page errors порівнюються з найновішим попереднім durable page observation
  цього проєкту за повною URL разом із query. Однаковий попередній error
  suppress-иться; зникнення URL з наступного Delta не вважається resolution;
  error надсилається знову після healthy latest observation. Для URL без
  жодного попереднього observation перша помилка є новою, включно з першим
  crawl нового проєкту. Для сесій без project lineage page-error email
  пропускається; execution-failure повідомлення залишаються активними. Crawl-
  failure email показує збережену причину PageRank finalization або втрати
  buffer rows, окремо від наявних page errors; для історичних сесій без цього
  metadata перевіряється лише точний session-specific crawler error у вузькому
  часовому вікні. Якщо причину неможливо встановити, лист прямо повідомляє про
  відсутність retained evidence і не приписує execution failure окремій
  сторінці. Email показує повний public path сторінки, робить URL clickable в
  HTML і залишає повний URL як plain text; довгі HTML-посилання переносяться в
  межах рядка. URL userinfo, fragment та значення чутливих query-параметрів
  редагуються. У листі показуються перші 50 page errors; якщо їх більше,
  додається кількість пропущених. Actual fetch-error reason теж включається
  після credential/URL sanitization та обмежується 1 024 символами;
  raw fetch-error body ніколи не включається.
- Worker створює activation watermark під час першого запуску і не надсилає
  історичні session events. Для late-visible завершених sessions кожен tick
  перевіряє обмежене п'ятихвилинне вікно (не раніше activation watermark) і
  виключає sessions, уже позначені durable scan ledger; sessions, уперше
  видимі ClickHouse поза цим вікном, не гарантовано будуть знайдені. Основний
  keyset cursor рухається лише за результатами основного запиту, а не overlap
  запиту. Durable SQLite
  receipts дедуплікують session/event/admin після рестарту. Provider retries
  обмежені трьома спробами протягом однієї години зі стабільним Resend
  idempotency key. Історія розрізняє pending, failed, skipped, unknown та
  `accepted` (Resend прийняв запит, це не підтвердження доставки до inbox).
- In-app announcements із remote feed та opt-out settings.
- Optional anonymous telemetry та окремий explicit session-recording consent.
- Responsive desktop/mobile layouts, keyboard-oriented table controls і
  localized labels.
- Переклади: English, Arabic, German, Spanish, French, Hebrew, Indonesian,
  Italian, Japanese, Korean, Dutch, Polish, Portuguese, Russian, Turkish і
  Chinese.

## 25. CLI і desktop GUI

CLI commands:

- `crawlobserver crawl` - start crawl;
- `crawlobserver serve` - start web server/UI;
- `crawlobserver gui` - start desktop GUI;
- `crawlobserver sessions` - list sessions;
- `crawlobserver report external-links` - table або CSV report;
- `crawlobserver migrate` - create/update ClickHouse schema;
- `crawlobserver install-clickhouse` - install managed ClickHouse binary;
- `crawlobserver update` - check/apply self-update;
- `crawlobserver version` - print version.

Configuration підтримує YAML, `CRAWLOBSERVER_*` environment variables і CLI
flags. Web UI компілюється в Go binary, тому production не потребує Node.js.

## 26. Storage, backup та recovery

- ClickHouse columnar storage, partitioned by crawl session.
- Managed ClickHouse mode або external ClickHouse connection.
- Batch inserts і configurable flush interval.
- ZSTD-compressed stored HTML.
- Automatic schema migrations.
- SQLite store для users, API keys, project settings та integration metadata.
- Manual backup list/create/restore/delete через API/UI.
- Scheduled backups за замовчуванням виконуються раз на 24 години та зберігають
  дві останні копії; interval і retention залишаються configurable. Для
  фіксованого щоденного часу можна задати `backup.time` у форматі `HH:MM` і
  `backup.timezone` як IANA timezone; без timezone використовується локальна
  timezone сервера. `backup.retain_weekly: 1` зберігає найновіший archive з
  трьох різних local dates і найновіший archive попереднього calendar week
  (Monday-Sunday); overlapping dates deduplicate, а найближчий попередній
  critical export зберігається для кожного retained archive. Calendar-mode
  scheduled і manual export не prune-ять exports до успішного full archive;
  SQLite/config-only pre-update copies are marked `-pre-update` and count
  against `backup.retain` separately, so they do not displace full archives;
  existing unmarked copies are not reclassified. `0` залишає count-based
  `backup.retain`. App restart не
  створює зайву копію, якщо останній scheduled archive ще не прострочений.
- Critical-data export є окремим recovery-шляхом. Scheduled full archive зберігає
  DDL `gsc_analytics`, але не дублює її rows, які входять до critical export;
  manual full backup залишається самодостатнім і містить усі таблиці.
- Session retention scheduler.
- ClickHouse працює з logger level `information`; `trace_log`,
  `processors_profile_log` і невикористаний OpenTelemetry span log не
  зберігаються постійно. `system.query_log` має rolling 24-hour TTL за
  `event_time`; решта operational system logs мають триденний TTL. Фізичне
  видалення TTL рядків відбувається асинхронно під час звичайних merges, тому
  це не є суворою фізичною межею. Файлові логи обмежені 100 MB і трьома
  ротаціями.
- Host systemd timer підтримує active parts явного allowlist ClickHouse system
  logs у межах 150,000,000 bytes, видаляючи найстаріший за `event_time` part
  лише коли сума перевищує бюджет. Це може скоротити історію нижче TTL-вікна;
  inactive parts очікують звичайного фізичного cleanup ClickHouse, тож диск
  може тимчасово перевищувати бюджет. Age discovery повторюється до десяти разів
  під час churn; тривала нестабільність завершує oneshot видимою помилкою systemd,
  а наступний timer tick повторює перевірку.
- Docker JSON logs app і ClickHouse обмежені трьома файлами по 20 MB.
- Host-side ClickHouse log rotation, compression і триденний retention для
  Docker deployment без restart ClickHouse.

## 27. Deployment та operations

- Docker image і Docker Compose stack для app, ClickHouse та migration tool.
- App доступний через loopback binding; ClickHouse не потребує published host
  ports.
- Tailscale-only deployment pattern.
- Health endpoint `/api/health`.
- Versioned GHCR images і GitHub Actions build workflow.
- App-only deploy та rollback scripts із `--no-deps`.
- Safe restart guard перевіряє active/queued crawl sessions і відмовляється
  перезапускати app за замовчуванням.
- Read-only `CHECK_ONLY=1` preflight.
- Production правило: не перезапускати ClickHouse під час звичайного app rollout.
- Passwordless production rollout вимагає `RESEND_API_KEY`, verified sender у
  `RESEND_FROM`, правильний публічний HTTPS `server.public_url` і чинну
  адміністраторську cookie-сесію до початку deployment. Без будь-якої з цих
  передумов rollout зупиняється; password login не повертається як workaround.
- Automatic migrations, startup logging і recent-log inspection.
- Runtime resource limits для application memory та GOMAXPROCS. Docker
  deployment не встановлює ClickHouse cgroup memory cap; per-query і
  spill-to-disk safeguards лишаються увімкненими, а production rollout
  перевіряє достатній host RAM.
- Self-update status і apply flow для supported installations.

## 28. Відомі межі

- Core Web Vitals report містить lab data з crawl environment, а не real-user
  CrUX field data.
- Provider-backed Authority/Backlinks/Rankings функції залежать від зовнішнього
  provider account та API availability.
- Historical sessions, створені до збереження певної provenance, можуть мати
  explicit `unavailable` замість вигаданого discovery source.
- JavaScript rendering потребує доступного Chromium binary.
- Збережений HTML і повторний reparse доступні лише для sessions, де HTML був
  збережений або відповідні дані вже були persisted.
- Current Snapshot публікує лише trusted data; raw failed/untrusted sessions
  залишаються видимими окремо для audit.
- Email-сповіщення про Quality, backup та інші категорії operational errors не
  входять до цієї функції. Resend також використовується для passwordless
  запрошень і login codes.
