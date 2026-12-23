// The customer's ordering page. The table's QR code opens it with ?t=TOKEN.
// The customer picks dishes, places the order, then pays at the counter by
// showing the order's code; the kitchen only gets it once it is paid.
//
// State is kept in localStorage per table, so a reload (or the phone
// locking) comes back to the same cart or order.

const token = new URLSearchParams(location.search).get("t") ?? "";
const app = document.getElementById("app");
const store = scopedStorage(`qr:${token}:`);

// What the page shows. view is one of: no-token, loading, unavailable, menu,
// review, status.
let state = {
  view: "loading",
  table: "",
  menu: null,
  reason: "",
  cart: new Map(store.get("cart") ?? []), // itemId → qty
  orderId: store.get("order") ?? "",
  order: null, // the last answer about orderId
  notice: "",
  busy: false,
};

// Bumped whenever polling should stop, e.g. on leaving the status view.
let pollGeneration = 0;

start();

function start() {
  if (token === "") return show({ view: "no-token" });
  if (state.orderId !== "") return openOrder(state.orderId);
  loadTable();
}

function show(patch) {
  state = { ...state, ...patch };
  store.set("cart", [...state.cart]);
  render();
}

// ---- Talking to the relay ----

async function api(path, options = {}) {
  const res = await fetch(path, {
    ...options,
    cache: "no-store",
    headers: options.body === undefined ? undefined : { "Content-Type": "application/json" },
  });
  const body = await res.json().catch(() => ({}));
  if (!res.ok) throw Object.assign(new Error(body.message ?? res.statusText), { status: res.status, body });
  return body;
}

async function loadTable({ then = "menu" } = {}) {
  try {
    const t = await api(`/api/table?t=${encodeURIComponent(token)}`);
    if (!t.available) return show({ view: "unavailable", table: t.table, reason: t.reason, menu: null });
    show({ view: then, table: t.table, menu: t.menu, cart: dropMissing(state.cart, t.menu) });
  } catch (err) {
    if (err.body?.error === "bad-token") return show({ view: "no-token" });
    show({ view: "unavailable", reason: "network" });
  }
}

async function placeOrder() {
  // The id is kept until the relay answers, so a retry after a lost
  // connection is the same order, never a second one.
  const id = store.get("placing") ?? newUUID();
  store.set("placing", id);
  const lines = [...state.cart].map(([itemId, qty]) => ({ itemId, qty }));
  show({ busy: true, notice: "" });
  try {
    const order = await api("/api/orders", { method: "POST", body: JSON.stringify({ token, id, lines }) });
    store.remove("placing");
    store.set("order", id);
    show({ busy: false, cart: new Map(), orderId: id, order, view: "status" });
    poll(id);
  } catch (err) {
    placeFailed(err);
  }
}

function placeFailed(err) {
  const code = err.body?.error;
  if (code !== undefined) store.remove("placing"); // the relay answered: a new attempt is a new order
  if (code === "sold-out" || code === "unknown-item") {
    const name = dishName(err.body.item);
    state.cart.delete(err.body.item);
    show({ busy: false, notice: `${name} is sold out and was taken off. 已售罄，已从订单删除。` });
    return loadTable({ then: "review" });
  }
  if (code === "unavailable") return show({ busy: false, view: "unavailable", reason: err.body.reason });
  if (code === "bad-token") return show({ busy: false, view: "no-token" });
  if (code === "rate-limited") return show({ busy: false, notice: "Too many orders from this table. Please order at the counter. 下单太频繁，请到柜台点餐。" });
  if (code === "too-large") return show({ busy: false, notice: `${err.body.message}. Please order large amounts at the counter. 数量太多，请到柜台点餐。` });
  show({ busy: false, notice: "Couldn't send your order. Check your connection and try again. 发送失败，请重试。" });
}

async function openOrder(id) {
  try {
    const order = await api(`/api/orders/${id}`);
    show({ view: "status", orderId: id, order });
    poll(id);
  } catch (err) {
    if (err.status === 404) return show({ view: "status", orderId: id, order: { status: "lost", lines: [] } });
    show({ view: "status", orderId: id, order: state.order ?? { status: "sending", lines: [] } });
    setTimeout(() => openOrder(id), 3000);
  }
}

// poll follows the order until nothing more can happen to it, waiting on
// the relay between changes rather than asking over and over.
async function poll(id) {
  const generation = ++pollGeneration;
  while (generation === pollGeneration && isLive(state.order?.status)) {
    try {
      const order = await api(`/api/orders/${id}?wait=25`);
      if (generation !== pollGeneration) return;
      show({ order });
    } catch (err) {
      if (generation !== pollGeneration) return;
      if (err.status === 404) return show({ order: { ...state.order, status: "lost" } });
      await sleep(3000);
    }
  }
}

function isLive(status) {
  return status === "sending" || status === "pending";
}

// ---- Leaving the status view ----

// A pending order keeps being followed, so the menu's banner stays current.
function orderMore() {
  if (!isLive(state.order?.status)) {
    pollGeneration++;
    store.remove("order");
    show({ orderId: "", order: null });
  }
  loadTable();
}

// After a rejected order, put its dishes back in the cart to try again.
function tryAgain() {
  const cart = new Map(state.order.lines.map((l) => [l.itemId, l.qty]));
  pollGeneration++;
  store.remove("order");
  show({ cart, orderId: "", order: null });
  loadTable({ then: cart.size > 0 ? "review" : "menu" });
}

// ---- Cart ----

function setQty(itemId, qty) {
  if (qty <= 0) state.cart.delete(itemId);
  else state.cart.set(itemId, qty);
  if (state.view === "review" && state.cart.size === 0) return show({ view: "menu" });
  show({});
}

function cartLines() {
  return [...state.cart].flatMap(([itemId, qty]) => {
    const item = findItem(itemId);
    return item === undefined ? [] : [{ ...item, qty }];
  });
}

function cartTotal() {
  return cartLines().reduce((sum, l) => sum + l.price * l.qty, 0);
}

function cartCount() {
  return [...state.cart.values()].reduce((sum, qty) => sum + qty, 0);
}

function findItem(id) {
  for (const c of state.menu?.categories ?? []) {
    const item = c.items.find((it) => it.id === id);
    if (item !== undefined) return item;
  }
  return undefined;
}

// Takes dishes that are gone or sold out out of a saved cart.
function dropMissing(cart, menu) {
  const ok = new Set(menu.categories.flatMap((c) => c.items.filter((it) => !it.soldOut).map((it) => it.id)));
  return new Map([...cart].filter(([id]) => ok.has(id)));
}

function dishName(id) {
  const item = findItem(id);
  return item === undefined ? "A dish" : label(item);
}

// ---- Views ----

function render() {
  app.replaceChildren(...viewFor(state.view)().filter((el) => el != null));
  app.className = `view-${state.view}`;
}

function viewFor(view) {
  if (view === "no-token") return noTokenView;
  if (view === "loading") return () => [h("p", { class: "center muted" }, "Loading… 加载中…")];
  if (view === "unavailable") return unavailableView;
  if (view === "menu") return menuView;
  if (view === "review") return reviewView;
  if (view === "status") return statusView;
  throw new Error(`unknown view ${view}`);
}

function noTokenView() {
  return [
    h("div", { class: "message" },
      h("h1", {}, "扫码点餐 · Order from your table"),
      h("p", {}, "Please scan the QR code on your table again. If it still doesn't work, please order at the counter."),
      h("p", { class: "muted" }, "请重新扫描桌上的二维码，或到柜台点餐。"),
    ),
  ];
}

const unavailableText = {
  offline: ["QR ordering isn't available right now.", "扫码点餐暂时不可用。"],
  closed: ["QR ordering is paused at the moment.", "扫码点餐暂停中。"],
  "unknown-table": ["This table can't take QR orders.", "这张桌暂不支持扫码点餐。"],
  network: ["We couldn't reach the restaurant. Check your connection.", "无法连接，请检查网络。"],
};

function unavailableView() {
  const [en, zh] = unavailableText[state.reason] ?? unavailableText.offline;
  return [
    header(),
    h("div", { class: "message" },
      h("p", {}, en, " Please order at the counter."),
      h("p", { class: "muted" }, zh, "请到柜台点餐。"),
      h("button", { class: "secondary", onclick: () => { show({ view: "loading" }); loadTable(); } }, "Try again 重试"),
    ),
  ];
}

function header() {
  return h("header", { class: "top" },
    h("span", { class: "brand" }, "頭啖湯"),
    state.table === "" ? null : h("span", { class: "table" }, `桌 Table ${state.table}`),
  );
}

function menuView() {
  const categories = state.menu.categories.filter((c) => c.items.length > 0);
  return [
    header(),
    lastOrderBanner(),
    h("nav", { class: "categories" },
      ...categories.map((c, i) => h("a", { href: `#cat-${i}` }, label(c))),
    ),
    ...categories.map((c, i) =>
      h("section", { class: "category", id: `cat-${i}` },
        h("h2", {}, label(c)),
        h("ul", { class: "items" }, ...c.items.map(itemRow)),
      ),
    ),
    h("p", { class: "muted center small" }, "Order here, then pay at the counter. 点好后请到柜台付款。"),
    cartBar(),
  ];
}

function lastOrderBanner() {
  if (state.order === null || !isLive(state.order.status)) return null;
  return h("button", { class: "banner", onclick: () => { show({ view: "status" }); poll(state.orderId); } },
    state.order.status === "pending" ? `Your order ${state.order.code} is waiting to be paid at the counter →` : "Your order is being sent →",
  );
}

function itemRow(item) {
  const qty = state.cart.get(item.id) ?? 0;
  return h("li", { class: item.soldOut ? "item sold-out" : "item" },
    h("div", { class: "item-name" },
      h("span", { class: "zh" }, item.name),
      item.nameEn ? h("span", { class: "en" }, item.nameEn) : null,
    ),
    h("span", { class: "price" }, money(item.price)),
    item.soldOut ? h("span", { class: "sold-out-tag" }, "Sold out 售罄") : stepper(item.id, qty),
  );
}

function stepper(itemId, qty) {
  if (qty === 0) return h("button", { class: "add", "aria-label": "Add", onclick: () => setQty(itemId, 1) }, "+");
  return h("span", { class: "stepper" },
    h("button", { "aria-label": "One less", onclick: () => setQty(itemId, qty - 1) }, "−"),
    h("span", { class: "qty" }, String(qty)),
    h("button", { "aria-label": "One more", onclick: () => setQty(itemId, qty + 1) }, "+"),
  );
}

function cartBar() {
  if (state.cart.size === 0) return null;
  return h("footer", { class: "bar" },
    h("button", { class: "primary", onclick: () => show({ view: "review", notice: "" }) },
      h("span", {}, `${cartCount()} items · ${money(cartTotal())}`),
      h("span", {}, "Review 查看 →"),
    ),
  );
}

function reviewView() {
  const lines = cartLines();
  return [
    header(),
    h("div", { class: "review" },
      h("button", { class: "link", onclick: () => show({ view: "menu", notice: "" }) }, "← Add more 继续点"),
      h("h1", {}, "Your order 您的订单"),
      state.notice === "" ? null : h("p", { class: "notice" }, state.notice),
      h("ul", { class: "items" },
        ...lines.map((l) =>
          h("li", { class: "item" },
            h("div", { class: "item-name" }, h("span", { class: "zh" }, l.name), l.nameEn ? h("span", { class: "en" }, l.nameEn) : null),
            h("span", { class: "price" }, money(l.price * l.qty)),
            stepper(l.id, l.qty),
          ),
        ),
      ),
      h("div", { class: "total" }, h("span", {}, "Total 合计"), h("span", {}, money(cartTotal()))),
      h("p", { class: "muted" }, "After ordering, pay at the counter. Your order goes to the kitchen once it's paid."),
      h("p", { class: "muted" }, "下单后请到柜台付款，付款后厨房才开始做。"),
    ),
    h("footer", { class: "bar" },
      h("button", { class: "primary", disabled: state.busy || lines.length === 0, onclick: placeOrder },
        state.busy ? "Sending… 发送中…" : `Place order 下单 · ${money(cartTotal())}`,
      ),
    ),
  ];
}

const rejectedText = {
  "sold-out": "Something in your order just sold out. 有菜品刚售罄。",
  "unknown-item": "Something in your order is no longer on the menu. 有菜品已下架。",
  "stale-menu": "The menu just changed. Please check your order. 菜单刚更新，请确认订单。",
  closed: "QR ordering was paused. Please order at the counter. 扫码点餐已暂停，请到柜台点餐。",
  unreachable: "We couldn't reach the counter. Please order there. 无法连接柜台，请到柜台点餐。",
};

function statusView() {
  const o = state.order;
  return [header(), h("div", { class: "status" }, ...statusBody(o)), statusActions(o)];
}

function statusBody(o) {
  if (o.status === "sending") return [h("div", { class: "spinner" }), h("h1", {}, "Sending your order… 正在发送…")];
  if (o.status === "pending") {
    return [
      h("p", {}, "Please go to the counter, show this code and pay"),
      h("p", { class: "muted" }, "请到柜台出示此单号并付款"),
      h("div", { class: "code" }, o.code),
      h("p", { class: "due" }, money(o.total)),
      orderLines(o),
      h("p", { class: "muted small" }, "Your order goes to the kitchen once it's paid. 付款后开始制作。"),
    ];
  }
  if (o.status === "paid") {
    return [
      h("div", { class: "tick" }, "✓"),
      h("h1", {}, "Paid. Your food is on its way."),
      h("p", { class: "muted" }, "已付款，正在为您准备。"),
      h("div", { class: "code small-code" }, o.code),
      orderLines(o),
    ];
  }
  if (o.status === "dismissed") return [h("h1", {}, "This order was cancelled at the counter."), h("p", { class: "muted" }, "此订单已在柜台取消。")];
  if (o.status === "expired") return [h("h1", {}, "This order expired because it wasn't paid."), h("p", { class: "muted" }, "订单未付款，已过期。请重新下单。")];
  if (o.status === "rejected") return [h("h1", {}, rejectedText[o.reason] ?? "Your order couldn't be taken. Please order at the counter. 无法下单，请到柜台点餐。")];
  return [
    h("h1", {}, "We can't find this order any more."),
    h("p", {}, "If you paid, it's on its way. Otherwise please ask at the counter."),
    h("p", { class: "muted" }, "找不到此订单。如已付款，菜品正在准备；如未付款，请到柜台询问。"),
  ];
}

function statusActions(o) {
  if (o.status === "sending") return null;
  if (o.status === "rejected" || o.status === "expired") {
    return h("footer", { class: "bar" }, h("button", { class: "primary", onclick: tryAgain }, "Order again 重新下单"));
  }
  return h("footer", { class: "bar" }, h("button", { class: "secondary", onclick: orderMore }, "Order more 继续点餐"));
}

function orderLines(o) {
  if ((o.lines ?? []).length === 0) return null;
  return h("ul", { class: "summary" },
    ...o.lines.map((l) => h("li", {}, h("span", {}, `${l.qty} × ${label(l)}`), h("span", {}, money(l.price * l.qty)))),
  );
}

// ---- Helpers ----

// h builds an element. Text is always set as text, never parsed as HTML.
function h(tag, attrs, ...children) {
  const el = document.createElement(tag);
  for (const [key, value] of Object.entries(attrs)) {
    if (key.startsWith("on")) el.addEventListener(key.slice(2), value);
    else if (value === true) el.setAttribute(key, "");
    else if (value !== false && value != null) el.setAttribute(key, value);
  }
  el.append(...children.filter((c) => c != null));
  return el;
}

function label({ name, nameEn }) {
  return nameEn ? `${name} ${nameEn}` : name;
}

function money(cents) {
  return `$${(cents / 100).toFixed(2)}`;
}

function sleep(ms) {
  return new Promise((resolve) => setTimeout(resolve, ms));
}

function newUUID() {
  if (crypto.randomUUID) return crypto.randomUUID();
  const b = crypto.getRandomValues(new Uint8Array(16));
  b[6] = (b[6] & 0x0f) | 0x40;
  b[8] = (b[8] & 0x3f) | 0x80;
  const hex = [...b].map((x) => x.toString(16).padStart(2, "0")).join("");
  return `${hex.slice(0, 8)}-${hex.slice(8, 12)}-${hex.slice(12, 16)}-${hex.slice(16, 20)}-${hex.slice(20)}`;
}

// localStorage under a prefix, tolerating private browsing where it fails.
function scopedStorage(prefix) {
  return {
    get(key) {
      try {
        return JSON.parse(localStorage.getItem(prefix + key) ?? "null") ?? undefined;
      } catch {
        return undefined;
      }
    },
    set(key, value) {
      try {
        localStorage.setItem(prefix + key, JSON.stringify(value));
      } catch {}
    },
    remove(key) {
      try {
        localStorage.removeItem(prefix + key);
      } catch {}
    },
  };
}
