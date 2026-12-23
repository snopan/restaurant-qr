// The customer's ordering page. The table's QR code opens it with ?t=TOKEN.
// The customer picks dishes, places the order, then pays at the counter by
// showing the order's code; the kitchen only gets it once it is paid.
//
// The cart and the orders placed from this phone are kept in localStorage
// per table, so a reload (or the phone locking) comes back to them. The
// language is kept for every table.

const BRAND = "頭啖湯";
const BRAND_EN = "First Taste";
const LANGS = [["en", "English"], ["zh", "中文"]];
// Orders older than this drop out of the history, unless still live.
const HISTORY_MS = 12 * 60 * 60 * 1000;

const token = new URLSearchParams(location.search).get("t") ?? "";
const app = document.getElementById("app");
const store = scopedStorage(`qr:${token}:`);
const prefs = scopedStorage("qr:");

// What the page shows. view is one of: no-token, loading, unavailable, menu,
// cart, status (one order), orders (the history).
let state = {
  lang: initialLang(),
  view: "loading",
  table: "",
  menu: null,
  reason: "",
  cart: new Map(store.get("cart") ?? []), // itemId → qty
  orders: loadHistory(), // the orders placed from this phone, newest first
  orderId: "", // the order the status view shows
  sheet: null, // the dish being looked at: { itemId, qty, inCart }
  langMenu: false, // the language menu is open
  notice: "",
  busy: false,
};

function start() {
  if (token === "") return show({ view: "no-token" });
  for (const o of state.orders) if (isLive(o.status)) follow(o.id);
  // Coming back to a live order (the tab was reloaded on the way to the
  // counter) shows its code straight away.
  const latest = state.orders[0];
  if (latest !== undefined && isLive(latest.status)) {
    show({ view: "status", orderId: latest.id });
    return loadTable({ then: null });
  }
  render();
  loadTable();
}

function show(patch) {
  state = { ...state, ...patch };
  store.set("cart", [...state.cart]);
  render();
}

// ---- Language ----

function initialLang() {
  const saved = prefs.get("lang");
  if (saved === "en" || saved === "zh") return saved;
  return (navigator.language ?? "").toLowerCase().startsWith("zh") ? "zh" : "en";
}

function setLang(lang) {
  prefs.set("lang", lang);
  show({ lang, langMenu: false });
}

function t(key, ...args) {
  const v = strings[state.lang][key] ?? strings.en[key];
  return typeof v === "function" ? v(...args) : v;
}

// name is a dish's or category's name in the chosen language. The POS
// always has the Chinese name; the English one may be missing.
function name({ name, nameEn }) {
  return state.lang === "en" && nameEn ? nameEn : name;
}

const strings = {
  en: {
    title: "Order",
    loading: "Loading…",
    table: (id) => `Table ${id}`,
    heroSub: "Order from your table, then pay at the counter.",
    footnote: "Your order goes to the kitchen once it's paid at the counter.",
    soldOut: "Sold out",
    add: "Add",
    inCart: (n) => `${n} in cart`,
    viewCart: "View cart",
    yourCart: "Your cart",
    emptyCart: "Your cart is empty",
    emptyCartSub: "Add a few dishes from the menu.",
    browseMenu: "Browse menu",
    addMore: "Add more items",
    subtotal: "Subtotal",
    total: "Total",
    gst: "Prices include GST",
    howItWorks: "After you place your order, show its code at the counter and pay. The kitchen starts once it's paid.",
    placeOrder: (m) => `Place order · ${m}`,
    sending: "Sending…",
    addToCart: (m) => `Add to cart · ${m}`,
    updateCart: (m) => `Update cart · ${m}`,
    removeFromCart: "Remove from cart",
    close: "Close",
    back: "Back",
    less: "One less",
    more: "One more",
    order: "Order",
    orders: "Orders",
    yourOrders: "Your orders",
    noOrders: "No orders yet",
    noOrdersSub: "Orders you place from this phone show up here.",
    paidTotal: "Paid",
    dueTotal: "To pay at counter",
    items: (n) => (n === 1 ? "1 item" : `${n} items`),
    placedAt: (time) => `Placed at ${time}`,
    status: {
      sending: "Sending",
      pending: "Awaiting payment",
      paid: "Paid",
      dismissed: "Cancelled",
      expired: "Expired",
      rejected: "Not placed",
      lost: "Unknown",
    },
    sendingTitle: "Sending your order…",
    sendingSub: "This only takes a moment.",
    pendingLead: "Show this code at the counter and pay",
    amountDue: "Amount due",
    paidTitle: "Paid — your food is being prepared",
    paidSub: "Sit back, we'll bring it to your table.",
    dismissedTitle: "Cancelled at the counter",
    dismissedSub: "This order won't be made. Ask at the counter if that's a surprise.",
    expiredTitle: "This order expired",
    expiredSub: "It wasn't paid in time. You can place it again.",
    rejectedTitle: "Your order couldn't be placed",
    rejected: {
      "sold-out": "Something in your order just sold out.",
      "unknown-item": "Something in your order is no longer on the menu.",
      "stale-menu": "The menu just changed. Please check your order and try again.",
      closed: "QR ordering was paused. Please order at the counter.",
      unreachable: "We couldn't reach the counter. Please order there.",
    },
    rejectedOther: "Please order at the counter.",
    lostTitle: "We can't find this order any more",
    lostSub: "If you paid, it's on its way. Otherwise please ask at the counter.",
    stepPlaced: "Ordered",
    stepPay: "Pay at counter",
    stepKitchen: "Preparing",
    orderAgain: "Order again",
    backToMenu: "Back to menu",
    orderMore: "Order more",
    allOrders: "All orders",
    livePending: (code) => `Order ${code} — waiting for payment`,
    liveSending: "Your order is being sent",
    liveSub: "Tap to show the code at the counter",
    paymentPaid: "Paid",
    paymentDue: "To pay at counter",
    paymentNone: "Not charged",
    unavailable: {
      offline: "QR ordering isn't available right now.",
      closed: "QR ordering is paused at the moment.",
      "unknown-table": "This table can't take QR orders.",
      network: "We couldn't reach the restaurant. Check your connection.",
    },
    orderAtCounter: "Please order at the counter.",
    tryAgain: "Try again",
    noTokenTitle: "Scan the QR code on your table",
    noTokenSub: "This link doesn't work. Please scan the code on your table again, or order at the counter.",
    soldOutRemoved: (dish) => `${dish} just sold out and was taken out of your cart.`,
    rateLimited: "Too many orders from this table. Please order at the counter.",
    tooLarge: "That's a big order! Please order large amounts at the counter.",
    sendFailed: "Couldn't send your order. Check your connection and try again.",
    aDish: "A dish",
  },
  zh: {
    title: "扫码点餐",
    loading: "加载中…",
    table: (id) => `${id} 号桌`,
    heroSub: "在座位上点餐，然后到柜台付款。",
    footnote: "在柜台付款后，厨房才开始制作。",
    soldOut: "已售罄",
    add: "加入",
    inCart: (n) => `已选 ${n}`,
    viewCart: "查看购物车",
    yourCart: "购物车",
    emptyCart: "购物车是空的",
    emptyCartSub: "去菜单里挑几道菜吧。",
    browseMenu: "浏览菜单",
    addMore: "继续点菜",
    subtotal: "小计",
    total: "合计",
    gst: "价格已含消费税 (GST)",
    howItWorks: "下单后，请到柜台出示单号并付款。付款后厨房才开始制作。",
    placeOrder: (m) => `下单 · ${m}`,
    sending: "发送中…",
    addToCart: (m) => `加入购物车 · ${m}`,
    updateCart: (m) => `更新购物车 · ${m}`,
    removeFromCart: "从购物车删除",
    close: "关闭",
    back: "返回",
    less: "减一份",
    more: "加一份",
    order: "订单",
    orders: "订单",
    yourOrders: "我的订单",
    noOrders: "还没有订单",
    noOrdersSub: "用这部手机下的订单会显示在这里。",
    paidTotal: "已付款",
    dueTotal: "待柜台付款",
    items: (n) => `${n} 件`,
    placedAt: (time) => `${time} 下单`,
    status: {
      sending: "发送中",
      pending: "待付款",
      paid: "已付款",
      dismissed: "已取消",
      expired: "已过期",
      rejected: "未下单",
      lost: "未知",
    },
    sendingTitle: "正在发送订单…",
    sendingSub: "请稍候。",
    pendingLead: "请到柜台出示此单号并付款",
    amountDue: "应付金额",
    paidTitle: "已付款，正在为您准备",
    paidSub: "请稍坐，我们会把菜送到您的桌上。",
    dismissedTitle: "订单已在柜台取消",
    dismissedSub: "此订单不会制作。如有疑问请到柜台询问。",
    expiredTitle: "订单已过期",
    expiredSub: "订单未及时付款。您可以重新下单。",
    rejectedTitle: "无法下单",
    rejected: {
      "sold-out": "订单里有菜品刚售罄。",
      "unknown-item": "订单里有菜品已下架。",
      "stale-menu": "菜单刚更新，请确认订单后重试。",
      closed: "扫码点餐已暂停，请到柜台点餐。",
      unreachable: "无法连接柜台，请到柜台点餐。",
    },
    rejectedOther: "请到柜台点餐。",
    lostTitle: "找不到此订单",
    lostSub: "如已付款，菜品正在准备；如未付款，请到柜台询问。",
    stepPlaced: "已下单",
    stepPay: "柜台付款",
    stepKitchen: "制作中",
    orderAgain: "重新下单",
    backToMenu: "返回菜单",
    orderMore: "继续点餐",
    allOrders: "全部订单",
    livePending: (code) => `订单 ${code} 待付款`,
    liveSending: "订单发送中",
    liveSub: "点击查看单号，到柜台出示",
    paymentPaid: "已付款",
    paymentDue: "待柜台付款",
    paymentNone: "未收费",
    unavailable: {
      offline: "扫码点餐暂时不可用。",
      closed: "扫码点餐暂停中。",
      "unknown-table": "这张桌暂不支持扫码点餐。",
      network: "无法连接餐厅，请检查网络。",
    },
    orderAtCounter: "请到柜台点餐。",
    tryAgain: "重试",
    noTokenTitle: "请扫描桌上的二维码",
    noTokenSub: "此链接无效。请重新扫描桌上的二维码，或到柜台点餐。",
    soldOutRemoved: (dish) => `${dish} 刚售罄，已从购物车删除。`,
    rateLimited: "此桌下单太频繁，请到柜台点餐。",
    tooLarge: "订单数量太多，请到柜台点餐。",
    sendFailed: "订单发送失败，请检查网络后重试。",
    aDish: "有一道菜",
  },
};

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

// loadTable fetches the table and its menu, then shows the view then; with
// then null it only refreshes what the page knows.
async function loadTable({ then = "menu" } = {}) {
  try {
    const tbl = await api(`/api/table?t=${encodeURIComponent(token)}`);
    if (!tbl.available) {
      return show({ table: tbl.table, reason: tbl.reason, menu: null, ...(then === null ? {} : { view: "unavailable" }) });
    }
    show({ table: tbl.table, menu: tbl.menu, cart: dropMissing(state.cart, tbl.menu), ...(then === null ? {} : { view: then }) });
  } catch (err) {
    if (err.body?.error === "bad-token") return show({ view: "no-token" });
    if (then !== null) show({ view: "unavailable", reason: "network" });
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
    remember(order);
    show({ busy: false, cart: new Map(), orderId: id, view: "status" });
    follow(id);
  } catch (err) {
    placeFailed(err);
  }
}

function placeFailed(err) {
  const code = err.body?.error;
  if (code !== undefined) store.remove("placing"); // the relay answered: a new attempt is a new order
  if (code === "sold-out" || code === "unknown-item") {
    const dish = dishName(err.body.item);
    state.cart.delete(err.body.item);
    show({ busy: false, notice: t("soldOutRemoved", dish) });
    return loadTable({ then: "cart" });
  }
  if (code === "unavailable") return show({ busy: false, view: "unavailable", reason: err.body.reason });
  if (code === "bad-token") return show({ busy: false, view: "no-token" });
  if (code === "rate-limited") return show({ busy: false, notice: t("rateLimited") });
  if (code === "too-large") return show({ busy: false, notice: t("tooLarge") });
  show({ busy: false, notice: t("sendFailed") });
}

// follow keeps an order up to date until nothing more can happen to it,
// waiting on the relay between changes rather than asking over and over.
const following = new Set();

async function follow(id) {
  if (following.has(id)) return;
  following.add(id);
  let wait = ""; // the first look answers at once
  try {
    while (isLive(findOrder(id)?.status)) {
      try {
        const order = await api(`/api/orders/${id}${wait}`);
        wait = "?wait=25";
        remember(order);
        show({});
      } catch (err) {
        if (err.status === 404) {
          remember({ id, status: "lost" });
          show({});
          return;
        }
        await sleep(3000);
      }
    }
  } finally {
    following.delete(id);
  }
}

function isLive(status) {
  return status === "sending" || status === "pending";
}

// ---- Order history ----

function loadHistory() {
  let orders = store.get("orders") ?? [];
  // Before the history, the page kept only the last order's id.
  const old = store.get("order");
  if (old !== undefined) {
    store.remove("order");
    if (!orders.some((o) => o.id === old)) {
      orders.push({ id: old, status: "sending", lines: [], total: 0, submittedAt: new Date().toISOString() });
    }
  }
  const cutoff = Date.now() - HISTORY_MS;
  orders = orders.filter((o) => isLive(o.status) || Date.parse(o.submittedAt) > cutoff);
  orders.sort(byNewest);
  store.set("orders", orders);
  return orders;
}

// remember records what the relay said about an order. What it no longer
// says (a forgotten order has no lines) is kept from before.
function remember(order) {
  const before = findOrder(order.id) ?? {};
  const merged = { ...before, ...order };
  if ((order.lines ?? []).length === 0 && (before.lines ?? []).length > 0) {
    merged.lines = before.lines;
    merged.total = before.total;
  }
  merged.submittedAt ??= new Date().toISOString();
  const orders = [merged, ...state.orders.filter((o) => o.id !== order.id)].sort(byNewest);
  state = { ...state, orders };
  store.set("orders", orders);
}

function findOrder(id) {
  return state.orders.find((o) => o.id === id);
}

function byNewest(a, b) {
  return Date.parse(b.submittedAt) - Date.parse(a.submittedAt);
}

// ---- Navigation ----

function goMenu() {
  show({ view: state.menu === null ? "loading" : "menu", notice: "" });
  loadTable();
}

function openOrder(id) {
  show({ view: "status", orderId: id });
  if (isLive(findOrder(id)?.status)) follow(id);
}

// After a rejected or expired order, put its dishes back in the cart.
function tryAgain(o) {
  const cart = new Map((o.lines ?? []).map((l) => [l.itemId, l.qty]));
  show({ cart, notice: "" });
  loadTable({ then: cart.size > 0 ? "cart" : "menu" });
}

// ---- Cart ----

function setQty(itemId, qty) {
  if (qty <= 0) state.cart.delete(itemId);
  else state.cart.set(itemId, qty);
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
  return cartLines().reduce((sum, l) => sum + l.qty, 0);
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
  return item === undefined ? t("aDish") : name(item);
}

function lineCount(o) {
  return (o.lines ?? []).reduce((sum, l) => sum + l.qty, 0);
}

// ---- Rendering ----

let lastView = null;
let menuScroll = 0;

function render() {
  document.documentElement.lang = state.lang === "zh" ? "zh-CN" : "en";
  document.title = `${BRAND} ${BRAND_EN} · ${t("title")}`;
  if (lastView === "menu" && state.view !== "menu") menuScroll = scrollY;
  const tabsLeft = document.getElementById("tabs")?.scrollLeft ?? 0;

  app.replaceChildren(...viewFor(state.view)().flat().filter((el) => el != null));
  app.className = `view-${state.view}`;

  if (state.view !== lastView) scrollTo(0, state.view === "menu" ? menuScroll : 0);
  const tabs = document.getElementById("tabs");
  if (tabs !== null) tabs.scrollLeft = tabsLeft;
  lastView = state.view;
  updateSpy(false);
  renderSheet();
}

function viewFor(view) {
  switch (view) {
    case "no-token": return noTokenView;
    case "loading": return loadingView;
    case "unavailable": return unavailableView;
    case "menu": return menuView;
    case "cart": return cartView;
    case "status": return statusView;
    case "orders": return ordersView;
  }
  throw new Error(`unknown view ${view}`);
}

function header({ back, title } = {}) {
  return h("header", { class: "top" },
    back === undefined
      ? h("div", { class: "brand" },
          h("span", { class: "brand-name" }, h("span", {}, BRAND), h("span", { class: "brand-en" }, BRAND_EN)),
          state.table === "" ? null : h("span", { class: "chip" }, t("table", state.table)))
      : h("div", { class: "brand" },
          h("button", { class: "icon-btn", "aria-label": t("back"), onclick: back }, icon("back")),
          h("span", { class: "top-title" }, title)),
    h("div", { class: "top-actions" },
      langMenu(),
      token === "" || state.view === "orders" ? null : ordersButton()),
  );
}

// langMenu is the globe button and the list of languages it opens.
function langMenu() {
  const open = state.langMenu;
  return h("div", { class: "lang-menu" },
    h("button", {
      class: "icon-btn", "aria-label": "Language 语言", "aria-haspopup": "true", "aria-expanded": open ? "true" : "false",
      onclick: () => show({ langMenu: !open }),
    }, icon("globe")),
    !open ? null : h("ul", { class: "lang-list", role: "menu" },
      ...LANGS.map(([lang, label]) =>
        h("li", {},
          h("button", {
            role: "menuitemradio", "aria-checked": state.lang === lang ? "true" : "false",
            lang: lang === "zh" ? "zh-CN" : "en", onclick: () => setLang(lang),
          }, h("span", {}, label), state.lang === lang ? icon("check") : null),
        ),
      ),
    ),
  );
}

// A tap anywhere outside the language menu, or Escape, closes it.
addEventListener("click", (e) => {
  if (state.langMenu && !e.target.closest(".lang-menu")) show({ langMenu: false });
});
addEventListener("keydown", (e) => {
  if (e.key === "Escape" && state.langMenu) show({ langMenu: false });
});

function ordersButton() {
  const live = state.orders.filter((o) => isLive(o.status)).length;
  return h("button", { class: "icon-btn", "aria-label": t("yourOrders"), onclick: () => show({ view: "orders" }) },
    icon("receipt"),
    live === 0 ? null : h("span", { class: "badge" }, String(live)),
  );
}

function loadingView() {
  return [header(), h("div", { class: "empty" }, h("div", { class: "spinner" }), h("p", { class: "muted" }, t("loading")))];
}

function noTokenView() {
  return [
    header(),
    h("div", { class: "empty" },
      h("div", { class: "empty-icon" }, icon("scan")),
      h("h1", {}, t("noTokenTitle")),
      h("p", { class: "muted" }, t("noTokenSub")),
    ),
  ];
}

function unavailableView() {
  return [
    header(),
    liveOrderCards(),
    h("div", { class: "empty" },
      h("div", { class: "empty-icon" }, icon("alert")),
      h("h1", {}, t("unavailable")[state.reason] ?? t("unavailable").offline),
      h("p", { class: "muted" }, t("orderAtCounter")),
      h("button", { class: "secondary", onclick: () => { show({ view: "loading" }); loadTable(); } }, t("tryAgain")),
    ),
  ];
}

// -- Menu --

function menuView() {
  const categories = state.menu.categories.filter((c) => c.items.length > 0);
  return [
    header(),
    h("section", { class: "hero" },
      h("h1", {}, BRAND),
      h("p", { class: "hero-en" }, BRAND_EN),
      h("p", { class: "muted" }, t("heroSub")),
    ),
    liveOrderCards(),
    categories.length < 2 ? null : h("nav", { class: "tabs", id: "tabs" },
      ...categories.map((c, i) =>
        h("a", { href: `#cat-${i}`, "data-cat": String(i), onclick: (e) => { e.preventDefault(); scrollToCategory(i); } }, name(c)),
      ),
    ),
    ...categories.map((c, i) =>
      h("section", { class: "category", id: `cat-${i}`, "data-cat": String(i) },
        h("h2", {}, name(c)),
        h("ul", { class: "items" }, ...c.items.map(itemRow)),
      ),
    ),
    h("p", { class: "footnote" }, t("footnote")),
    cartButton(),
  ];
}

function liveOrderCards() {
  return state.orders.filter((o) => isLive(o.status)).map((o) =>
    h("button", { class: "live-card", onclick: () => openOrder(o.id) },
      h("span", { class: "live-icon" }, icon(o.status === "pending" ? "clock" : "send")),
      h("span", { class: "live-text" },
        h("strong", {}, o.status === "pending" ? t("livePending", o.code) : t("liveSending")),
        h("span", {}, t("liveSub")),
      ),
      icon("chevron"),
    ),
  );
}

function itemRow(item) {
  const qty = state.cart.get(item.id) ?? 0;
  return h("li", { class: cls("item", item.soldOut && "sold-out", item.image && "has-image") },
    h("button", { class: "item-main", disabled: item.soldOut === true, onclick: () => openSheet(item.id) },
      h("span", { class: "item-text" },
        h("span", { class: "item-name" }, name(item)),
        h("span", { class: "item-price" }, item.soldOut ? t("soldOut") : money(item.price)),
        qty === 0 ? null : h("span", { class: "item-in-cart" }, t("inCart", qty)),
      ),
      item.image ? h("span", { class: "media item-media" }, picture(item.image)) : null,
    ),
    item.soldOut ? null : qty === 0
      ? h("button", { class: "quick-add", "aria-label": `${t("add")} ${name(item)}`, onclick: () => setQty(item.id, 1) }, icon("plus"))
      : h("button", { class: "quick-add has-qty", "aria-label": t("inCart", qty), onclick: () => openSheet(item.id) }, String(qty)),
  );
}

function cartButton() {
  const count = cartCount();
  if (count === 0) return null;
  return h("footer", { class: "bar" },
    h("button", { class: "primary cart-btn", onclick: () => show({ view: "cart", notice: "" }) },
      h("span", { class: "cart-count" }, String(count)),
      h("span", {}, t("viewCart")),
      h("span", {}, money(cartTotal())),
    ),
  );
}

// The category tabs follow the scrolling, and scroll the menu when tapped.
let spyQueued = false;
addEventListener("scroll", () => {
  if (spyQueued) return;
  spyQueued = true;
  requestAnimationFrame(() => { spyQueued = false; updateSpy(true); });
}, { passive: true });

let activeCat = -1;
// A tapped tab stays chosen while the page scrolls to it, even if a short
// last category means the page stops short of it.
let pinnedUntil = 0;

function updateSpy(smooth) {
  const tabs = document.getElementById("tabs");
  if (state.view !== "menu" || tabs === null) return;
  if (Date.now() < pinnedUntil) return markTab(tabs, activeCat, false);
  const line = tabs.getBoundingClientRect().bottom + 24;
  const sections = [...app.querySelectorAll(".category")];
  let current = 0;
  for (const s of sections) if (s.getBoundingClientRect().top <= line) current = Number(s.dataset.cat);
  if (innerHeight + scrollY >= document.documentElement.scrollHeight - 4) current = sections.length - 1;
  markTab(tabs, current, smooth);
}

function markTab(tabs, i, smooth) {
  let active = null;
  for (const a of tabs.querySelectorAll("a")) {
    const on = Number(a.dataset.cat) === i;
    a.classList.toggle("active", on);
    if (on) active = a;
  }
  if (active !== null && i !== activeCat) {
    tabs.scrollTo({ left: active.offsetLeft - 16, behavior: smooth ? "smooth" : "auto" });
  }
  activeCat = i;
}

function scrollToCategory(i) {
  const section = document.getElementById(`cat-${i}`);
  const tabs = document.getElementById("tabs");
  if (section === null || tabs === null) return;
  // Where the tabs will sit once stuck under the header, not where they
  // are now: at the top of the page they have not stuck yet.
  const stuckBottom = (document.querySelector(".top")?.offsetHeight ?? 0) + tabs.offsetHeight;
  const top = section.getBoundingClientRect().top + scrollY - stuckBottom - 8;
  pinnedUntil = Date.now() + 1000;
  scrollTo({ top, behavior: "smooth" });
  markTab(tabs, i, true);
}

// -- The dish sheet --
//
// The sheet is drawn outside #app so the menu re-rendering underneath (an
// order update arriving) does not restart its animation.

let overlay = null;
let sheetEl = null;

function openSheet(itemId) {
  const inCart = state.cart.get(itemId);
  state.sheet = { itemId, qty: inCart ?? 1, inCart: inCart !== undefined };
  renderSheet();
}

function closeSheet() {
  state.sheet = null;
  renderSheet();
}

function renderSheet() {
  const item = state.sheet === null ? undefined : findItem(state.sheet.itemId);
  if (item === undefined || item.soldOut || state.view !== "menu") {
    state.sheet = null;
    if (overlay !== null) {
      const closing = overlay;
      overlay = sheetEl = null;
      closing.classList.add("closing");
      setTimeout(() => closing.remove(), 200);
      document.body.classList.remove("locked");
    }
    return;
  }
  if (overlay === null) {
    sheetEl = h("div", { class: "sheet", role: "dialog", "aria-modal": "true" });
    overlay = h("div", { class: "overlay", onclick: (e) => { if (e.target === e.currentTarget) closeSheet(); } }, sheetEl);
    document.body.append(overlay);
    document.body.classList.add("locked");
  }
  const { qty, inCart } = state.sheet;
  const min = inCart ? 0 : 1;
  const setSheetQty = (n) => { state.sheet.qty = Math.max(min, n); renderSheet(); };
  const confirm = () => { setQty(item.id, qty); closeSheet(); };
  sheetEl.setAttribute("aria-label", name(item));
  sheetEl.replaceChildren(
    h("button", { class: "icon-btn sheet-close", "aria-label": t("close"), onclick: closeSheet }, icon("close")),
    item.image ? h("div", { class: "media sheet-media" }, picture(item.image)) : h("div", { class: "sheet-spacer" }),
    h("div", { class: "sheet-body" },
      h("h2", {}, name(item)),
      h("p", { class: "sheet-price" }, money(item.price)),
      h("div", { class: "sheet-qty" },
        h("button", { class: "round", "aria-label": t("less"), disabled: qty <= min, onclick: () => setSheetQty(qty - 1) }, icon("minus")),
        h("span", { class: "sheet-qty-n", "aria-live": "polite" }, String(qty)),
        h("button", { class: "round", "aria-label": t("more"), onclick: () => setSheetQty(qty + 1) }, icon("plus")),
      ),
    ),
    h("div", { class: "sheet-foot" },
      h("button", { class: cls("primary", qty === 0 && "danger"), onclick: confirm },
        qty === 0 ? t("removeFromCart") : inCart ? t("updateCart", money(item.price * qty)) : t("addToCart", money(item.price * qty)),
      ),
    ),
  );
}

addEventListener("keydown", (e) => { if (e.key === "Escape" && state.sheet !== null) closeSheet(); });

// -- Cart --

function cartView() {
  const lines = cartLines();
  const top = header({ back: goMenu, title: t("yourCart") });
  if (lines.length === 0) {
    return [
      top,
      h("div", { class: "empty" },
        h("div", { class: "empty-icon" }, icon("bag")),
        h("h1", {}, t("emptyCart")),
        h("p", { class: "muted" }, t("emptyCartSub")),
        h("button", { class: "secondary", onclick: goMenu }, t("browseMenu")),
      ),
    ];
  }
  const total = cartTotal();
  return [
    top,
    h("div", { class: "page" },
      state.notice === "" ? null : h("p", { class: "notice" }, icon("alert"), h("span", {}, state.notice)),
      h("ul", { class: "cart-lines" },
        ...lines.map((l) =>
          h("li", { class: "cart-line" },
            l.image ? h("span", { class: "media thumb" }, picture(l.image)) : null,
            h("div", { class: "cart-line-text" },
              h("span", { class: "item-name" }, name(l)),
              h("span", { class: "muted small" }, money(l.price)),
              stepper(l.id, l.qty),
            ),
            h("span", { class: "line-total" }, money(l.price * l.qty)),
          ),
        ),
      ),
      h("button", { class: "link", onclick: goMenu }, icon("plus"), t("addMore")),
      h("div", { class: "totals" },
        h("div", { class: "row" }, h("span", {}, t("subtotal")), h("span", {}, money(total))),
        h("div", { class: "row grand" }, h("span", {}, t("total")), h("span", {}, money(total))),
        h("p", { class: "muted small" }, t("gst")),
      ),
      h("div", { class: "info-card" }, icon("info"), h("p", {}, t("howItWorks"))),
    ),
    h("footer", { class: "bar" },
      h("button", { class: "primary", disabled: state.busy, onclick: placeOrder },
        state.busy ? t("sending") : t("placeOrder", money(total)),
      ),
    ),
  ];
}

function stepper(itemId, qty) {
  return h("span", { class: "stepper" },
    h("button", { "aria-label": t("less"), onclick: () => setQty(itemId, qty - 1) }, icon(qty === 1 ? "trash" : "minus")),
    h("span", { class: "qty" }, String(qty)),
    h("button", { "aria-label": t("more"), onclick: () => setQty(itemId, qty + 1) }, icon("plus")),
  );
}

// -- One order --

function statusView() {
  const o = findOrder(state.orderId);
  if (o === undefined) return menuOrLoading();
  return [
    header({ back: goMenu, title: o.code ? `${t("order")} ${o.code}` : t("order") }),
    h("div", { class: "page" },
      statusHero(o),
      o.status === "pending" || o.status === "paid" ? tracker(o) : null,
      (o.lines ?? []).length === 0 ? null : receipt(o),
    ),
    statusActions(o),
  ];
}

function menuOrLoading() {
  state.view = state.menu === null ? "loading" : "menu";
  return viewFor(state.view)();
}

function statusHero(o) {
  switch (o.status) {
    case "sending":
      return h("div", { class: "hero-status" },
        h("div", { class: "spinner" }),
        h("h1", {}, t("sendingTitle")),
        h("p", { class: "muted" }, t("sendingSub")));
    case "pending":
      return h("div", { class: "hero-status" },
        h("p", { class: "lead" }, t("pendingLead")),
        h("div", { class: "code" }, o.code),
        h("p", { class: "muted" }, t("amountDue")),
        h("p", { class: "due" }, money(o.total)));
    case "paid":
      return h("div", { class: "hero-status" },
        h("div", { class: "status-icon ok" }, icon("check")),
        h("h1", {}, t("paidTitle")),
        h("p", { class: "muted" }, t("paidSub")));
    case "dismissed":
      return failHero(t("dismissedTitle"), t("dismissedSub"));
    case "expired":
      return failHero(t("expiredTitle"), t("expiredSub"));
    case "rejected":
      return failHero(t("rejectedTitle"), t("rejected")[o.reason] ?? t("rejectedOther"));
  }
  return failHero(t("lostTitle"), t("lostSub"), "neutral");
}

function failHero(title, sub, tone = "bad") {
  return h("div", { class: "hero-status" },
    h("div", { class: `status-icon ${tone}` }, icon(tone === "bad" ? "close" : "info")),
    h("h1", {}, title),
    h("p", { class: "muted" }, sub));
}

// tracker shows where a placed order is: ordered, paid, being made.
function tracker(o) {
  const reached = o.status === "paid" ? 3 : 1;
  const steps = [t("stepPlaced"), t("stepPay"), t("stepKitchen")];
  return h("ol", { class: "tracker" },
    ...steps.map((label, i) =>
      h("li", { class: cls(i < reached && "done", i === reached && "current") },
        h("span", { class: "dot" }, i < reached ? icon("check") : null),
        h("span", { class: "step-label" }, label),
      ),
    ),
  );
}

function receipt(o) {
  return h("div", { class: "card receipt" },
    h("div", { class: "receipt-head" },
      h("span", {}, [o.table || state.table ? t("table", o.table || state.table) : null, t("placedAt", clock(o.submittedAt))].filter(Boolean).join(" · ")),
      statusPill(o.status),
    ),
    orderLines(o),
    h("div", { class: "row grand" }, h("span", {}, t("total")), h("span", {}, money(o.total))),
    h("div", { class: "row payment" }, h("span", {}, paymentText(o.status)), h("span", {}, o.status === "paid" ? money(o.total) : "")),
  );
}

function paymentText(status) {
  if (status === "paid") return t("paymentPaid");
  if (isLive(status)) return t("paymentDue");
  return t("paymentNone");
}

function orderLines(o) {
  return h("ul", { class: "lines" },
    ...(o.lines ?? []).map((l) =>
      h("li", {},
        h("span", { class: "line-qty" }, `${l.qty}×`),
        h("span", { class: "line-name" }, name(l)),
        h("span", { class: "line-price" }, money(l.price * l.qty)),
      ),
    ),
  );
}

function statusActions(o) {
  if (o.status === "sending") return null;
  const buttons = [];
  if ((o.status === "rejected" || o.status === "expired") && (o.lines ?? []).length > 0) {
    buttons.push(h("button", { class: "primary", onclick: () => tryAgain(o) }, t("orderAgain")));
  }
  buttons.push(h("button", { class: "secondary", onclick: goMenu }, o.status === "pending" || o.status === "paid" ? t("orderMore") : t("backToMenu")));
  if (state.orders.length > 1) buttons.push(h("button", { class: "link center", onclick: () => show({ view: "orders" }) }, t("allOrders")));
  return h("footer", { class: "bar" }, h("div", { class: "stack" }, ...buttons));
}

// -- Order history --

function ordersView() {
  const top = header({ back: goMenu, title: t("yourOrders") });
  if (state.orders.length === 0) {
    return [
      top,
      h("div", { class: "empty" },
        h("div", { class: "empty-icon" }, icon("receipt")),
        h("h1", {}, t("noOrders")),
        h("p", { class: "muted" }, t("noOrdersSub")),
        h("button", { class: "secondary", onclick: goMenu }, t("browseMenu")),
      ),
    ];
  }
  const sum = (status) => state.orders.filter((o) => o.status === status).reduce((s, o) => s + (o.total ?? 0), 0);
  const due = sum("pending");
  return [
    top,
    h("div", { class: "page" },
      h("div", { class: "stats" },
        h("div", { class: "stat" }, h("span", {}, t("paidTotal")), h("strong", {}, money(sum("paid")))),
        h("div", { class: cls("stat", due > 0 && "warn") }, h("span", {}, t("dueTotal")), h("strong", {}, money(due))),
      ),
      h("ul", { class: "order-list" }, ...state.orders.map(orderCard)),
    ),
  ];
}

function orderCard(o) {
  const n = lineCount(o);
  return h("li", {},
    h("button", { class: "card order-card", onclick: () => openOrder(o.id) },
      h("div", { class: "order-card-head" },
        h("span", { class: "order-card-title" },
          o.code ? h("strong", {}, `#${o.code}`) : null,
          h("span", { class: "muted" }, clock(o.submittedAt)),
        ),
        statusPill(o.status),
      ),
      n === 0 ? null : orderLines(o),
      h("div", { class: "order-card-foot" },
        h("span", { class: "muted" }, n === 0 ? paymentText(o.status) : `${t("items", n)} · ${paymentText(o.status)}`),
        h("strong", {}, money(o.total ?? 0)),
      ),
    ),
  );
}

function statusPill(status) {
  return h("span", { class: `pill pill-${status}` }, t("status")[status] ?? t("status").lost);
}

// ---- Helpers ----

// h builds an element. Text is always set as text, never parsed as HTML.
function h(tag, attrs, ...children) {
  const el = document.createElement(tag);
  setAttrs(el, attrs);
  el.append(...children.flat().filter((c) => c != null && c !== false));
  return el;
}

function setAttrs(el, attrs) {
  for (const [key, value] of Object.entries(attrs)) {
    if (key.startsWith("on")) el.addEventListener(key.slice(2), value);
    else if (value === true) el.setAttribute(key, "");
    else if (value !== false && value != null) el.setAttribute(key, value);
  }
}

function cls(...names) {
  return names.filter(Boolean).join(" ");
}

// picture is a dish's photo. One that fails to load leaves the tinted
// placeholder behind it.
function picture(src) {
  return h("img", { src, alt: "", loading: "lazy", decoding: "async", onerror: (e) => e.currentTarget.remove() });
}

const iconPaths = {
  back: "M15 18l-6-6 6-6",
  chevron: "M9 18l6-6-6-6",
  close: "M18 6L6 18M6 6l12 12",
  plus: "M12 5v14M5 12h14",
  minus: "M5 12h14",
  check: "M20 6L9 17l-5-5",
  trash: "M4 7h16M10 11v6M14 11v6M6 7l1 13h10l1-13M9 7V4h6v3",
  receipt: "M6 3h12v18l-3-2-3 2-3-2-3 2V3zM9 8h6M9 12h6M9 16h3",
  info: "M12 21a9 9 0 100-18 9 9 0 000 18zM12 16v-4M12 8h.01",
  alert: "M12 21a9 9 0 100-18 9 9 0 000 18zM12 8v4M12 16h.01",
  clock: "M12 21a9 9 0 100-18 9 9 0 000 18zM12 7v5l3 2",
  send: "M22 2L11 13M22 2l-7 20-4-9-9-4 20-7z",
  bag: "M5 8h14l-1 12H6L5 8zM9 8a3 3 0 016 0",
  globe: "M12 21a9 9 0 100-18 9 9 0 000 18zM3 12h18M12 3c2.5 2.5 3.8 5.5 3.8 9s-1.3 6.5-3.8 9c-2.5-2.5-3.8-5.5-3.8-9S9.5 5.5 12 3z",
  scan: "M4 8V5a1 1 0 011-1h3M16 4h3a1 1 0 011 1v3M20 16v3a1 1 0 01-1 1h-3M8 20H5a1 1 0 01-1-1v-3M8 12h8",
};

function icon(name) {
  const ns = "http://www.w3.org/2000/svg";
  const svg = document.createElementNS(ns, "svg");
  setAttrs(svg, {
    class: "icon", viewBox: "0 0 24 24", fill: "none", stroke: "currentColor", "stroke-width": "2",
    "stroke-linecap": "round", "stroke-linejoin": "round", "aria-hidden": "true",
  });
  const path = document.createElementNS(ns, "path");
  path.setAttribute("d", iconPaths[name]);
  svg.append(path);
  return svg;
}

function money(cents) {
  return `$${((cents ?? 0) / 100).toFixed(2)}`;
}

function clock(iso) {
  const d = new Date(iso);
  if (Number.isNaN(d.getTime())) return "";
  return d.toLocaleTimeString(state.lang === "zh" ? "zh-CN" : "en", { hour: "numeric", minute: "2-digit" });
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

// Everything above is defined: go.
start();
