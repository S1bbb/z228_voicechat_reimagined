const el = (id) => document.getElementById(id);
const arrow = svg('<path d="M4 12h16m-7-7 7 7-7 7" stroke="currentColor" stroke-width="2.4"/>', "0 0 24 24");
const down = svg('<path d="M12 3v12m-5-5 5 5 5-5M4 16v5h16v-5" stroke="currentColor" stroke-width="2"/>', "0 0 24 24");
let server,
  profile,
  asOf,
  pages,
  index = 0,
  split = 0,
  onDismiss;
const pad = (i) => String(i).padStart(2, "0");
const esc = (value) =>
  String(value)
    .replaceAll("&", "&amp;")
    .replaceAll("<", "&lt;")
    .replaceAll(">", "&gt;")
    .replaceAll('"', "&quot;")
    .replaceAll("'", "&#39;");
const forms = new Intl.PluralRules("ru");
function n(count, ...words) {
  return count + " " + word(count, ...words);
}
function word(count, one, few, many) {
  return { one, few }[forms.select(count)] || many;
}
const pct = (x, total) => Math.round((100 * x) / total);
const msk = (ms) => new Date(ms + 10800000);
const date = (ms) => msk(ms).toLocaleDateString("ru-RU", { day: "numeric", month: "long", timeZone: "UTC" });
const clock = (ms) => msk(ms).toISOString().slice(11, 16);
const duration = (ms) => {
  const min = Math.floor(ms / 60000);
  if (!min) return ms > 0 && ms < 1000 ? "меньше секунды" : Math.floor(ms / 1000) + " с";
  return min < 60 ? min + " мин" : Math.floor(min / 60) + " ч " + pad(min % 60) + " мин";
};
function calendar() {
  const long = server.days.length > 100;
  return (
    '<div class="calendar"><div class="over">' +
    date(server.firstVoice) +
    " — " +
    date(asOf - 1) +
    '</div><div class="grid' +
    (long ? " long" : "") +
    '">' +
    server.days
      .map((active, i) => {
        const day = server.firstVoice + i * 86400000;
        return (
          '<span class="' + (active ? "" : "empty") + '" title="' + date(day) + '">' + msk(day).getUTCDate() + "</span>"
        );
      })
      .join("") +
    "</div></div>"
  );
}
function people(p) {
  return (
    '<div class="people">' +
    p.friends
      .map(
        ({ name, time }, i) =>
          '<div class="pal"><div class="face" style="background:' +
          ["#168192", "#426eae", "#a7644f"][i] +
          '">' +
          esc(Array.from(name)[0]) +
          '</div><b title="' +
          esc(name) +
          '">' +
          esc(name) +
          "</b><strong>" +
          duration(time) +
          "</strong></div>",
      )
      .join("") +
    "</div>"
  );
}
function award(p) {
  if (!p.total) return ["На связи", "В этом году твоя история началась с чата."];
  if (p.night >= p.total * 0.75)
    return ["Ночная смена", "С 21:00 до 03:00 прошло <b>" + pct(p.night, p.total) + "%</b> твоего времени в голосе."];
  if (p.people >= 10)
    return ["Душа компании", "С тобой в голосе побывали <b>" + n(p.people, "человек", "человека", "человек") + "</b>."];
  if (p.best >= 3 * 3600000) return ["Марафонец", "Самый долгий заход в голос — <b>" + duration(p.best) + "</b>."];
  return ["На связи", "Твоё время в голосе за год — <b>" + duration(p.total) + "</b>."];
}

function plot(hours) {
  return (
    '<div class="plot"><div class="over">Время в голосе по часам (МСК)</div><div class="bars">' +
    hours
      .map(
        (h, i) =>
          '<span title="' +
          pad(i) +
          ":00 — " +
          (h / 3600000).toFixed(1) +
          ' ч в сумме" class="' +
          (i < 3 || i >= 21 ? "hot" : "") +
          '" style="height:' +
          (100 * h) / Math.max(...hours) +
          '%"></span>',
      )
      .join("") +
    '</div><div class="axis">' +
    [0, 4, 8, 12, 16, 20].map((h) => "<span>" + pad(h) + ":00</span>").join("") +
    "</div></div>"
  );
}
function card(p) {
  const line = (t, x, y, size, c = "#fff", weight = 750, align = "start") =>
    '<text font-family="Segoe UI, sans-serif" font-weight="' +
    weight +
    '" font-size="' +
    size +
    '" fill="' +
    c +
    '" x="' +
    x +
    '" y="' +
    y +
    '" text-anchor="' +
    align +
    '" stroke="none">' +
    t +
    "</text>";
  const rows = p?.total
    ? [
        ["В голосе", duration(p.total)],
        ["Дней в голосе", p.days],
        ["Сообщений", p.messages],
      ]
    : p
      ? [
          ["Сообщений", p.messages],
          ["Вложений", p.files],
          ["Дней в голосе", 0],
        ]
      : [
          ["Вместе", duration(server.together)],
          ["Ников в голосе", server.users],
          ["Сообщений", server.messages],
        ];
  return svg(
    '<rect width="540" height="690" fill="#202328" stroke="none"/><rect x="1" y="1" rx="34" width="538" height="688" stroke-width="3" stroke="#41454e"/>' +
      line("ZALUPA228", 36, 52, 22, mint, 700) +
      line("Year Recap 2026", 504, 52, 22, "#c5acff", 650, "end") +
      place(
        art[p ? (p.night >= p.total * 0.75 && p.total > 0 ? "night" : "crowd") : "pair"]()
          .split('stroke-linejoin="round">')[1]
          .slice(0, -6),
        95,
        48,
        0.67,
      ) +
      line(
        p ? esc(p.name) : "Весь сервер",
        270,
        360,
        Math.min(54, 650 / (p?.name.length || 1)),
        "white",
        700,
        "middle",
      ) +
      line(p ? p.title : "На пять минут зашли", 270, 402, 30, mint, 650, "middle") +
      rows
        .map(
          ([k, v], i) =>
            line(k, 38, 472 + 63 * i, 25, "#b7bdc7", 500) +
            line(v, 502, 472 + 63 * i, 29, "white", 650, "end") +
            '<path d="M38 ' +
            (491 + 63 * i) +
            'h464" stroke="#ffffff22" stroke-width="2"/>',
        )
        .join("") +
      line("По " + date(asOf - 1) + " 2026", 270, 658, 20, "#a4acb9", 550, "middle"),
    "0 0 540 690",
  );
}
async function save() {
  const btn = el("save");
  const personal = index >= split;
  const url = URL.createObjectURL(new Blob([card(personal ? profile : null)], { type: "image/svg+xml;charset=utf-8" }));
  try {
    const img = new Image();
    img.src = url;
    await img.decode();
    const canvas = document.createElement("canvas");
    canvas.width = 1080;
    canvas.height = 1380;
    canvas.getContext("2d").drawImage(img, 0, 0, 1080, 1380);
    const a = document.createElement("a");
    a.href = canvas.toDataURL();
    a.download = "Z228-Year-Recap-2026-" + (personal ? profile.name : "server") + ".png";
    a.click();
  } catch {
    btn.textContent = "Ошибка. Повторить";
  } finally {
    URL.revokeObjectURL(url);
  }
}

function sharedPages(s) {
  const result = [];
  if (s.together)
    result.push({
      title: "«Я на пять минут»",
      number: duration(s.together),
      body:
        "Столько времени мы провели вместе в голосе." +
        (s.together >= 5 * 86400000
          ? " Это <b>" + Math.floor(s.together / 86400000) + " полных суток</b> в компании друг друга."
          : ""),
      note: "С " + date(s.firstVoice) + " по " + date(asOf - 1) + ". Считали встречи от двух человек.",
      artwork: art.pair(),
    });
  if (s.total) {
    result.push({
      title: "Если сложить время каждого",
      number: duration(s.total),
      body:
        "В голосе насчитали <b>" +
        n(s.users, "ник", "ника", "ников") +
        "</b> и <b>" +
        n(s.joins, "подключение", "подключения", "подключений") +
        "</b>.",
      note: pct(s.company, s.total) + "% времени рядом был кто-то ещё",
      artwork: art.cover(),
    });
    const active = s.days.filter(Boolean).length;
    if (active)
      result.push({
        title:
          active === s.days.length
            ? "Встречались каждый день"
            : active > s.days.length * 0.9
              ? "Встречались почти каждый день"
              : "Дни вместе",
        number: active + " из " + s.days.length,
        body:
          active === s.days.length - 1
            ? "<b>" +
              date(s.firstVoice + s.days.indexOf(false) * 86400000) +
              "</b> — единственный день, когда в голосе никто не пересёкся. Выходной, получается."
            : "Столько дней в голосовом канале собирались хотя бы двое.",
        artwork: calendar(),
      });
    const night = s.hours.reduce((sum, h, i) => sum + (i < 3 || i >= 21 ? h : 0), 0);
    const peak = s.hours.indexOf(Math.max(...s.hours));
    result.push({
      title: night > s.total / 2 ? "Завтра точно ляжем пораньше" : "Когда мы на связи",
      number: pct(night, s.total) + "%",
      body:
        "всего времени в голосе пришлось на промежуток <b>с 21:00 до 03:00</b>. Пик активности — с " +
        pad(peak) +
        ":00 до " +
        pad((peak + 1) % 24) +
        ":00.",
      artwork: plot(s.hours),
    });
  }
  if (s.longest) {
    const end = s.start + s.longest;
    result.push({
      title: msk(end).getUTCHours() < 7 ? "А потом уже утро" : "Самая долгая встреча",
      number: duration(s.longest),
      body:
        "С <b>" +
        date(s.start) +
        ", " +
        clock(s.start) +
        "</b> до <b>" +
        date(end) +
        ", " +
        clock(end) +
        "</b> в одном канале непрерывно оставались хотя бы двое.",
      artwork: art.night(),
    });
    result.push({
      title: "Все в один канал",
      number: n(s.peak, "человек", "человека", "человек"),
      body: "одновременно в канале <b>«" + esc(s.peakRoom) + "»</b>. Рекорд продержался " + duration(s.peakTime) + ".",
      note: date(s.peakAt) + " в " + clock(s.peakAt) + " по Москве",
      artwork: s.peak === 9 ? art.crowd() : art.pair(),
    });
  }
  const files = [
    [s.images, "картинка", "картинки", "картинок"],
    [s.video, "видео", "видео", "видео"],
    [s.audio, "аудиозапись", "аудиозаписи", "аудиозаписей"],
    [s.other, "файл", "файла", "файлов"],
  ]
    .filter((v) => v[0])
    .map((v) => n(...v));
  if (s.messages || !result.length)
    result.push({
      title: "А в чате?",
      number: String(s.messages),
      body:
        "Сообщения в открытых каналах. " +
        (s.authors ? "Авторов — <b>" + s.authors + "</b>. " : "") +
        (files.length ? "А ещё " + files.join(", ") + "." : ""),
      note: "Без ответов бота",
      artwork: art.chat(),
      chat: true,
    });
  if (!profile || (!profile.messages && !profile.total)) result.at(-1).save = true;
  return result;
}
function myPages(p) {
  if (!p) return [];
  if (!p.total && !p.messages)
    return [
      {
        title: "Добро пожаловать!",
        body: "У тебя пока нет личной статистики в открытых каналах.",
        artwork: art.cover(),
        type: "new",
      },
    ];
  const result = [];
  if (p.total) {
    result.push({
      title: "Твоё время в голосе",
      number: duration(p.total),
      body:
        "Всего <b>" +
        n(p.joins, "подключение", "подключения", "подключений") +
        "</b> за <b>" +
        n(p.days, "день", "дня", "дней") +
        "</b>. Самый долгий заход — <b>" +
        duration(p.best) +
        "</b>.",
      note: "С " + date(server.firstVoice) + " по " + date(asOf - 1),
      artwork: art.time(),
    });
    if (p.friends?.length)
      result.push({
        title: "Свои люди",
        number: duration(p.friends[0].time),
        body: "Больше всего времени в одном канале у тебя с <b>" + esc(p.friends[0].name) + "</b>.",
        note: "За это время с тобой в голосе — " + n(p.people, "человек", "человека", "человек"),
        artwork: people(p),
      });
    result.push({
      title: "Твой второй дом",
      number: "«" + esc(p.room) + "»",
      body: "Здесь прошло <b>" + pct(p.roomTime, p.total) + "% твоего времени</b> в голосе.",
      note: duration(p.roomTime) + " в этом канале",
      artwork: art.room(),
      type: "room",
    });
  }
  if (p.messages)
    result.push({
      title: "Твои сообщения",
      number: String(p.messages),
      body:
        word(p.messages, "сообщение", "сообщения", "сообщений") +
        " в открытых каналах." +
        (p.files ? " А ещё от тебя прилетело <b>" + n(p.files, "вложение", "вложения", "вложений") + "</b>." : ""),
      artwork: art.photos(),
    });
  const [title, why] = award(p);
  p.title = title;
  result.push({
    title: "Твой титул года",
    number: title,
    body: why + " До встречи в 2027-м!",
    artwork: '<div class="finalcard" id="card">' + card(p) + "</div>",
    type: "room end",
    save: true,
  });
  return result;
}
function initRecap(data, close) {
  server = data.server;
  profile = data.me;
  asOf = data.asOf;
  onDismiss = close;
  const shared = sharedPages(server);
  split = shared.length;
  pages = shared.concat(myPages(profile));
  el("banner").innerHTML = art.cover();
  el("start").querySelector(".arr").innerHTML = el("prev").innerHTML = arrow;
  el("period").textContent =
    "Итоги 2026 года по состоянию на " +
    date(asOf - 1) +
    ", " +
    clock(asOf - 1) +
    " МСК." +
    (server.firstVoice ? " История голоса с " + date(server.firstVoice) + "." : "");
  el("mine").hidden = !profile;
  if (!profile)
    el("invite").querySelector("p").textContent =
      "Собрали итоги всего сервера. Личные итоги доступны после входа в аккаунт.";
  invite();
}
function invite() {
  el("landing").hidden = false;
  el("story").hidden = true;
  el("start").focus({ preventScroll: true });
}
function later() {
  onDismiss?.();
}
function start() {
  el("landing").hidden = true;
  el("story").hidden = false;
  render(0);
  el("next").focus({ preventScroll: true });
}

function render(i) {
  index = i;
  const p = pages[index],
    mine = i >= split,
    last = i === pages.length - 1;
  const first = mine ? split : 0,
    size = mine ? pages.length - split : split;
  el("mine").setAttribute("aria-pressed", String(mine));
  el("shared").setAttribute("aria-pressed", String(!mine));
  const nav = el("progress");
  if (nav.dataset.first !== String(first)) {
    nav.dataset.first = first;
    nav.innerHTML = pages
      .slice(first, first + size)
      .map(
        (page, j) =>
          '<button aria-label="' +
          (j + 1) +
          ". " +
          page.title +
          '" title="' +
          page.title +
          '" onclick="render(' +
          (first + j) +
          ')"></button>',
      )
      .join("");
  }
  Array.from(nav.children).forEach((b, k) => {
    b.className = k + first < i ? "done" : "";
    if (k + first === i) b.setAttribute("aria-current", "step");
    else b.removeAttribute("aria-current");
  });
  const stage = el("stage");
  stage.className = p.type || "";
  const label = mine
    ? '<span class="avatar" style="background:#7953c9">' +
      esc(Array.from(profile.name)[0]) +
      "</span>" +
      esc(profile.name)
    : p.chat
      ? "Текстовые каналы"
      : "Голосовые каналы";
  const number = p.number
    ? '<div class="big ' +
      (p.number.length > 15 ? "compact" : "") +
      '">' +
      p.number.replace(/ (мин|ч|человек|из)(?= |$)/g, "<small> $1</small>") +
      "</div>"
    : "";
  stage.innerHTML =
    '<div class="copy"><div class="over">' +
    label +
    "</div><h2>" +
    p.title +
    "</h2>" +
    number +
    "<p>" +
    p.body +
    "</p>" +
    (p.note ? '<div class="note">' + p.note + "</div>" : "") +
    (p.save
      ? '<button id="save" class="primary" onclick="save()">' +
        down +
        (mine ? "Сохранить карточку" : "Сохранить итоги сервера") +
        "</button>"
      : "") +
    '</div><div class="figure">' +
    p.artwork +
    "</div>";
  void stage.offsetHeight;
  stage.classList.add("enter");
  el("count").textContent = pad(i - first + 1) + " / " + pad(size);
  el("next").innerHTML = last ? "Сначала" : (i === split - 1 ? "К моим итогам" : "Дальше") + arrow;
  el("next").className = last ? "link" : "primary";
  window.scrollTo(0, 0);
}
function go(by) {
  const next = index + by;
  if (next < 0) invite();
  else render(next % pages.length);
}
document.addEventListener("keydown", (e) => {
  if (el("about").open) return;
  if (el("story").hidden) {
    if (e.key === "Escape") later();
    return;
  }
  if (e.key === "ArrowRight") go(1);
  if (e.key === "ArrowLeft") go(-1);
  if (e.key === "Escape") later();
  if (e.key === "Home") render(0);
  if (e.key === "End") render(pages.length - 1);
});
let point;
el("stage").addEventListener("touchstart", (e) => (point = e.touches[0]), { passive: true });
el("stage").addEventListener(
  "touchend",
  (e) => {
    if (!point) return;
    const dx = e.changedTouches[0].clientX - point.clientX,
      dy = e.changedTouches[0].clientY - point.clientY;
    if (Math.abs(dx) > 50 && Math.abs(dx) > 1.5 * Math.abs(dy)) go(dx < 0 ? 1 : -1);
    point = null;
  },
  { passive: true },
);
