import { $, $$, h, avatar, avatarColor, setAvatarSource, lsGet, lsSet, randomId, renderMarkdown, mentionsMe, isEmojiOnly, fmtTime, fmtFull, fmtStamp, fmtDay, sameDay, fmtSize } from "./util.js";
import { editProfileImage } from "./profile-image.js";
import { icon } from "./icons.js";
import { Voice, micTest, voicePreview, sfx, unlockSfx, setSfxOutput, rtcConstructor, rtcDiagnostics, qualityLevel } from "./voice.js";
import { noiseSuppressionSupported } from "./noise.js";
import { VOICE_FILTERS } from "./voicefx.js";
import { isDesktop, initDesktop, desktopInfo, desktopPtt, desktopBinding, refreshInfo as refreshDesktopInfo, invoke as desktopInvoke, stateChanged as desktopStateChanged } from "./desktop.js";
import { EMOJI_GROUPS, QUICK_REACTIONS } from "./emoji.js";
import { maybeShowWhatsNew } from "./whatsnew.js";
import { closeRecap, openRecap } from "./recap.js";

// ============================================================ состояние

const DEFAULT_SETTINGS = {
  theme: "dark",
  design: "islands",
  palette: "default",
  inputDevice: "",
  outputDevice: "",
  outputVolume: 100,
  inputVolume: 100,
  echoCancellation: true,
  noiseSuppression: true,
  autoGainControl: true,
  rnnoise: false,
  voiceFilter: "none",
  gate: false,
  gateDb: -50,
  pushToTalk: false,
  pttKey: "",
  screenQuality: "1080p30",
  screenAudio: true,
  videoDevice: "",
  sounds: true,
  dmSound: true,
  voicePing: true,
  notifications: false,
};

const savedSettings = lsGet("z228.settings", {}) || {};
const S = {
  loginStep: "nick",
  settings: { ...DEFAULT_SETTINGS, ...savedSettings, design: document.documentElement.dataset.design || DEFAULT_SETTINGS.design },
  accountToken: lsGet("z228.accountToken", ""),
  clientId: lsGet("z228.clientId", "") || randomId(16),
  nick: lsGet("z228.nick", ""),
  returning: !!lsGet("z228.nick", ""), // заходил сюда раньше (для «Что нового»)
  password: lsGet("z228.password", ""),
  adminToken: lsGet("z228.adminToken", ""),
  ws: null,
  wsWanted: false,
  reconnectDelay: 1000,
  ready: false,
  me: null, // {id, nickname}
  admin: false,
  server: { name: "z228" },
  maxUploadBytes: 100 << 20,
  channels: [],
  users: [],
  view: "text", // "text" | "voice"
  textId: lsGet("z228.lastChannel", 0),
  stageVoiceId: 0,
  msgs: new Map(), // channelId -> {list, hasMore, loading, loaded}
  lastRead: lsGet("z228.read", {}),
  unread: new Map(), // channelId -> {count, mentions}
  typing: new Map(), // channelId -> Map(nick -> timeoutId)
  lastTypingSent: 0,
  drafts: new Map(), // черновики неактивных чатов, только в памяти этой вкладки
  replyTo: null,
  pending: [], // загружаемые вложения
  editingId: 0,
  volumes: lsGet("z228.volumes", {}),
  localMutes: lsGet("z228.localMutes", {}),
  muted: lsGet("z228.muted", false),
  deafened: lsGet("z228.deafened", false),
  voiceState: "disconnected",
  voiceChannelId: 0,
  rejoinVoiceId: 0,
  speaking: new Set(),
  ping: 0,
  focusTile: "",
  prevVoiceMembers: null,
  avatars: {}, // ник в нижнем регистре -> url
  watching: new Set(), // чьи трансляции экрана смотрим (по кнопке «Смотреть»)
  quality: {}, // id участника -> {rtt, loss, jitter}
  myStats: null, // подробная статистика своего соединения
};
setAvatarSource((nick) => S.avatars[nick.toLowerCase()] || "");
lsSet("z228.clientId", S.clientId);
if (savedSettings.design !== S.settings.design) lsSet("z228.settings", S.settings);

const voice = new Voice((type, payload) => send(type, payload), {
  onState: (st) => {
    S.voiceState = st;
    renderVoicePanel();
    renderStage();
  },
  onSpeaking: (set) => {
    S.speaking = set;
    for (const el of $$("[data-speak]")) el.classList.toggle("speaking", set.has(el.dataset.speak));
    desktopStateChanged();
  },
  onRemoteVideo: () => renderStage(),
  watchingScreen: id => S.watching.has(id) && S.view === "voice" && S.stageVoiceId === voice.channelId && !document.hidden,
  onCameraEnded: () => {
    send("voice-state", { camera: false });
    renderVoicePanel();
    renderStage();
  },
  onScreenEnded: () => {
    send("voice-state", { screen: false });
    renderVoicePanel();
    renderStage();
  },
  onError: (msg) => toast(msg, "error"),
  // связь с голосом оборвалась и не восстановилась — тихо заходим в тот же канал заново
  onRejoin: (id) => rejoinVoice(id),
  volumeKey: (userId) => {
    const u = userById(userId);
    return u ? u.nickname.toLowerCase() : userId;
  },
});
voice.settings = S.settings;
voice.volumes = S.volumes;
voice.localMutes = S.localMutes;
voice.muted = S.muted;
voice.deafened = S.deafened;
setSfxOutput(S.settings.outputDevice);

function saveSettings() {
  lsSet("z228.settings", S.settings);
  voice.settings = S.settings;
}

const userById = (id) => S.users.find((u) => u.id === id);
function onlineMembers() {
  const members = new Map();
  for (const user of S.users) {
    const key = user.nickname.toLowerCase();
    const current = members.get(key);
    if (!current || user.id === S.me?.id || (current.id !== S.me?.id && user.voiceChannelId && !current.voiceChannelId)) {
      members.set(key, user);
    }
  }
  return [...members.values()];
}
const channelById = (id) => S.channels.find((c) => c.id === id) || dmChannel(id);
// личный канал в виде канала: {id, kind: "dm", name: собеседник}
const dmChannel = (id) => {
  const d = (S.dms || []).find((x) => x.id === id);
  return d ? { id: d.id, kind: "dm", name: d.peer, peer: d.peer } : undefined;
};
const isTextLike = (ch) => !!ch && (ch.kind === "text" || ch.kind === "dm");
const isDm = (id) => !!(S.dms || []).find((x) => x.id === id);

// ---------- права ролей ----------
const PERM_ORDER = ["create_folders", "create_channels", "create_labels", "channels", "ai", "messages", "mute", "kick", "invites", "unlimited_upload", "admin"];
const PERM_LABELS = {
  ai: "Звать ИИ",
  messages: "Удалять чужие сообщения",
  mute: "Мьютить и двигать в голосе",
  kick: "Выгонять и банить",
  channels: "Управлять каналами",
  create_folders: "Создавать папки",
  create_channels: "Создавать каналы",
  create_labels: "Создавать метки",
  invites: "Ключи доступа",
  unlimited_upload: "Файлы без лимита",
  admin: "Полный админ",
};
function myPerms() {
  if (!S.me || !S.accountToken) return [];
  const r = (S.roles || []).find((x) => x.id === (S.userRoles || {})[S.me.nickname.toLowerCase()]);
  return (r && r.perms) || [];
}
function can(p) {
  if (S.admin) return true;
  const ps = myPerms();
  return ps.includes("admin") || ps.includes(p);
}
// есть ли хоть какие-то права управления (тогда видна «Администрирование»)
const canManage = () => adminTabs().length > 0;
const canCreateChannels = () => !S.channelCreateRestricted || can("create_channels") || can("channels");

// «был 5 мин назад»
function agoText(ts) {
  const d = Date.now() - ts;
  if (d < 60e3) return "только что";
  if (d < 3600e3) return Math.floor(d / 60e3) + " мин назад";
  if (d < 86400e3) return Math.floor(d / 3600e3) + " ч назад";
  if (d < 2 * 86400e3) return "вчера";
  if (d < 30 * 86400e3) return Math.floor(d / 86400e3) + " дн. назад";
  return "давно";
}
const textChannels = () => S.channels.filter((c) => c.kind === "text");
const voiceChannels = () => S.channels.filter((c) => c.kind === "voice");
const voiceMembers = (chId) => S.users.filter((u) => u.voiceChannelId === chId);
const myVoiceChannel = () => (S.me ? (userById(S.me.id) || {}).voiceChannelId || 0 : 0);

// ============================================================ WebSocket

function wsUrl() {
  return (location.protocol === "https:" ? "wss://" : "ws://") + location.host + "/ws";
}

function connect() {
  S.wsWanted = true;
  const ws = new WebSocket(wsUrl());
  S.ws = ws;
  ws.onopen = () => {
    ws.send(JSON.stringify({
      type: "hello", nickname: S.nick, clientId: S.clientId, password: S.password, adminToken: S.adminToken,
      accountPassword: S.loginStep === "nick" ? "" : $("#loginAccountPassword").value,
      accountToken: S.accountToken, registerAccount: S.loginStep === "register", setupPassword: S.loginStep === "setup",
    }));
  };
  ws.onmessage = (e) => {
    if (S.ws !== ws) return;
    let m;
    try {
      m = JSON.parse(e.data);
    } catch {
      return;
    }
    try {
      onMessage(m);
    } catch (err) {
      console.error("handler", m.type, err);
    }
  };
  ws.onclose = () => {
    if (S.ws !== ws) return;
    closeRecap();
    S.ws = null;
    const wasReady = S.ready;
    S.ready = false;
    if (voice.active) {
      S.rejoinVoiceId = voice.channelId;
      voice.leave(false);
    }
    if (!S.wsWanted) return;
    banner(wasReady ? "Связь с сервером потеряна. Переподключение…" : "Сервер недоступен. Повторная попытка…", true);
    setTimeout(() => S.wsWanted && connect(), S.reconnectDelay);
    S.reconnectDelay = Math.min(S.reconnectDelay * 2, 10000);
  };
}

function disconnect() {
  closeRecap();
  S.wsWanted = false;
  if (S.ws) {
    const ws = S.ws;
    S.ws = null;
    ws.close();
  }
  if (voice.active) voice.leave(false);
  S.ready = false;
}

function send(type, payload = {}) {
  if (S.ws && S.ws.readyState === WebSocket.OPEN) {
    S.ws.send(JSON.stringify({ type, ...payload }));
    return true;
  }
  return false;
}

function onMessage(m) {
  switch (m.type) {
    case "ready":
      return onReady(m);
    case "hello-rejected":
      disconnect();
      if (m.reason === "enter-password" || m.reason === "setup-password") {
        clearAccountSession();
        S.loginStep = m.reason === "setup-password" ? "setup" : "password";
        showLogin("", false, true);
        return;
      }
      if (m.reason === "unknown-account" || m.reason === "device" || m.reason === "nickname") S.loginStep = "nick";
      if (m.reason === "account") clearAccountSession();
      if (m.reason === "banned") S.password = "";
      if (m.reason === "key" || m.reason === "password" || m.reason === "banned") {
        lsSet("z228.password", "");
      }
      showLogin(m.message, m.reason === "key" || m.reason === "password", m.reason === "account");
      return;
    case "replaced":
      disconnect();
      showLogin("Вы открыли чат в другой вкладке. Здесь сессия закрыта.");
      return;
    case "kicked":
      if (m.reason === "account") {
        clearAccountSession();
        S.loginStep = "password";
      }
      disconnect();
      if (m.reason === "key" || m.reason === "banned") {
        S.password = "";
        lsSet("z228.password", "");
      }
      showLogin(m.message || "Вас отключили.", m.reason === "key" || m.reason === "banned", m.reason === "account");
      return;
    case "error":
      toast(m.message, "error");
      return;
    case "presence":
      return onPresence(m.users);
    case "quality":
      if (m.quality) S.quality[m.userId] = m.quality;
      else delete S.quality[m.userId];
      updateQualityEls(m.userId);
      return;
    case "channels":
      for (const ch of S.channels) {
        if (!m.channels.some((next) => next.id === ch.id)) {
          S.msgs.delete(ch.id);
          S.unread.delete(ch.id);
          if (S.textId === ch.id) closeLightbox();
        }
      }
      S.channels = m.channels;
      S.folders = m.folders || [];
      S.labelRoleIds = new Set(m.labelRoleIds || []);
      S.labelRules = m.labelRules || {};
      pruneDrafts();
      if (S.view === "voice" && !channelById(S.stageVoiceId)) S.view = "text";
      if (!isTextLike(channelById(S.textId))) {
        selectText(textChannels()[0]?.id || S.dms[0]?.id || 0);
      }
      renderAll();
      if (isAdminSection()) renderSettings();
      return;
    case "history":
      return onHistory(m);
    case "channel-created": {
      const folderId = channelById(m.id)?.folderId;
      if (folderId && collapsed[`folder-${folderId}`]) {
        delete collapsed[`folder-${folderId}`];
        lsSet("z228.collapsed", collapsed);
        renderChannels();
      }
      if (m.kind === "text") selectText(m.id);
      else toast("Голосовой канал создан.", "ok");
      return;
    }
    case "channel-create-policy":
      S.channelCreateRestricted = m.restricted;
      renderChannels();
      if (settingsSection === "adm-roles") renderSettings();
      return;
    case "message":
      return onNewMessage(m.message, m.nonce, m.from);
    case "message-update":
      return onMessageUpdate(m.message);
    case "message-delete":
      return onMessageDelete(m.id, m.channelId);
    case "typing":
      return onTyping(m.channelId, m.nickname);
    case "voice-joined":
      if (m.joinId !== voice.joinId) return;
      S.voiceChannelId = m.channelId;
      if (m.temporary) {
        voice.channelId = m.channelId;
        openStage(m.channelId);
      }
      renderVoicePanel();
      return;
    case "backup-link": {
      // одноразовая ссылка на архив — сразу запускаем скачивание
      const a = h("a", { href: m.url, download: "" });
      document.body.append(a);
      a.click();
      a.remove();
      toast("Готовлю архив — скачивание начнётся через пару секунд.", "ok");
      return;
    }
    case "voice-move":
      // админ перетащил нас в другой голосовой канал
      if (voice.active && voice.channelId !== m.channelId) joinVoice(m.channelId);
      return;
    case "voice-left":
      if (m.joinId && m.joinId !== voice.joinId) return; // хвост прошлого входа
      if (m.reconnect && voice.active) {
        // сервер закрыл соединение из-за сбоя (сменилась сеть, клиент не отвечал) — перезаходим сами
        voice.rejoin();
        return;
      }
      S.rejoinVoiceId = 0;
      if (voice.active) {
        voice.leave(false);
        sfx("leave");
      }
      S.voiceChannelId = 0;
      if (m.message) toast(m.message, "error");
      renderAll();
      return;
    case "rtc-offer":
      voice.onOffer(m.sdp, m.joinId);
      return;
    case "rtc-candidate":
      voice.onCandidate(m.candidate, m.joinId);
      return;
    case "admin":
      S.admin = !!m.ok;
      if (m.ok && m.token) {
        S.invitesRequested = false;
        S.adminToken = m.token;
        lsSet("z228.adminToken", m.token);
        toast("Вы вошли как администратор.", "ok");
      } else if (m.message) {
        toast(m.message, "error");
      } else if (!m.ok) {
        S.adminToken = "";
        lsSet("z228.adminToken", "");
      }
      renderAll();
      renderSettings(); // меню настроек зависит от прав
      return;
    case "account-password-changed":
      $(".profile-password")?.reset();
      toast("Пароль изменён. На других устройствах нужно войти заново.", "ok");
      return;
    case "account-password-saved":
      toast(`Пароль обновлён · ${m.name}`, "ok");
      if (settingsSection === "adm-accounts") renderSettings();
      return;
    case "roles":
      S.roles = m.roles || [];
      S.userRoles = m.userRoles || {};
      renderChannels();
      renderHeader();
      renderMembers();
      renderSettings();
      return;
    case "label-visibility-saved":
      toast("Видимость метки сохранена.", "ok");
      return;
    case "role-created":
      toast(can("admin") ? "Роль создана." : "Метка создана.", "ok");
      return;
    case "banner": {
      if (m.url) S.bannerImages.set(m.nickname, m.url);
      else S.bannerImages.delete(m.nickname);
      for (const banner of $$("[data-profile-banner]")) {
        if (banner.dataset.profileBanner === m.nickname) banner.style.backgroundImage = bannerImage(m.nickname);
      }
      if (m.nickname === S.me.nickname.toLowerCase() && settingsSection === "profile") renderSettings();
      return;
    }
    case "banner-color": {
      if (m.color) S.bannerColors.set(m.nickname, m.color);
      else S.bannerColors.delete(m.nickname);
      for (const banner of $$("[data-profile-banner]")) {
        if (banner.dataset.profileBanner === m.nickname) banner.style.backgroundColor = profileColor(m.nickname);
      }
      if (m.nickname === S.me.nickname.toLowerCase()) toast("Цвет фона сохранён.", "ok");
      return;
    }
    case "avatar":
      if (m.url) S.avatars[m.nickname] = m.url;
      else delete S.avatars[m.nickname];
      renderAll();
      if (S.view === "text") renderMessages({});
      if (settingsSection === "profile") renderSettings();
      return;
    case "invites":
      S.invites = m;
      if (settingsSection === "adm-access") renderSettings();
      return;
    case "dms":
      onDms(m.dms || []);
      return;
    case "dm-opened":
      selectText(m.id);
      return;
    case "voice-invite-sent":
      selectText(m.id);
      toast("Приглашение отправлено.");
      return;
    case "member": {
      const i = S.members.findIndex((x) => x.nickname.toLowerCase() === m.member.nickname.toLowerCase());
      if (i >= 0) S.members[i] = m.member;
      else S.members.unshift(m.member);
      if (settingsSection === "adm-people" || settingsSection === "adm-accounts") renderSettings();
      renderMembers();
      return;
    }
    case "member-gone": {
      const key = m.nickname.toLowerCase();
      if (m.deleted) { delete S.userRoles[key]; delete S.avatars[key]; S.bannerColors?.delete(key); S.bannerImages?.delete(key); }
      for (const field of $$(".access-members input")) {
        if (field.value === key) field.closest("label").remove();
      }
      S.members = S.members.filter((x) => x.nickname.toLowerCase() !== key);
      if (settingsSection === "adm-people" || settingsSection === "adm-accounts" || settingsSection === "adm-roles") renderSettings();
      renderMembers();
      return;
    }
    case "bans":
      S.bans = m.bans || [];
      if (isAdminSection()) renderSettings();
      return;
    case "ai-settings":
      S.aiSettings = m;
      if (isAdminSection()) renderSettings();
      return;
    case "ai-memory":
      S.aiMemory = m.items || [];
      if (isAdminSection()) renderSettings();
      return;
    case "year-recap":
      if (m.recap) openRecap(m.recap, () => lsSet("z228.recap.2026." + S.nick.toLowerCase(), "1"));
      else toast("Не удалось собрать итоги. Попробуй ещё раз через меню сервера.");
      return;
    case "voice-stats":
      if (S.onVoiceStats) S.onVoiceStats(m);
      return;
    case "pins":
      if (S.onPins && m.channelId === S.pinsChannel) S.onPins(m.messages);
      return;
    case "pins-changed":
      if (S.onPins && m.channelId === S.pinsChannel) send("pins", { channelId: m.channelId });
      if (m.channelId === S.textId && m.by !== S.me.nickname && m.pinned) toast(`${m.by} закрепил(а) сообщение.`);
      return;
    case "search-results":
      if (S.onSearch) S.onSearch(m);
      return;
    case "desktop-invite":
      S.desktopInvite = m;
      if (S.onDesktopInvite) S.onDesktopInvite(m);
      if (settingsSection === "adm-access") renderSettings();
      return;
    case "pong":
      S.ping = Math.round(performance.now() - m.t);
      renderVoicePanel();
      return;
  }
}

function onReady(m) {
  S.loginStep = "nick";
  S.accountToken = m.accountToken || "";
  lsSet("z228.accountToken", S.accountToken);
  $("#loginAccountPassword").value = "";
  keyInput.value = "";
  showServerKey(false);
  S.ready = true;
  S.reconnectDelay = 1000;
  S.me = { id: m.sessionId, nickname: m.nickname };
  S.nick = m.nickname;
  lsSet("z228.nick", S.nick);
  if (S.password) lsSet("z228.password", S.password);
  S.admin = !!m.admin;
  S.server = m.server || S.server;
  S.channels = m.channels || [];
  S.folders = m.folders || [];
  S.labelRoleIds = new Set(m.labelRoleIds || []);
  S.labelRules = m.labelRules || {};
  S.avatars = m.avatars || {};
  S.bannerImages = new Map(Object.entries(m.bannerImages || {}));
  S.bannerColors = new Map(Object.entries(m.bannerColors || {}));
  S.roles = m.roles || [];
  S.userRoles = m.userRoles || {};
  S.users = m.users || [];
  S.members = m.members || [];
  S.bot = m.bot || "AI";
  S.dms = [];
  onDms(m.dms || [], true);
  S.maxUploadBytes = m.maxUploadBytes || S.maxUploadBytes;
  S.mediaToken = m.mediaToken || "";
  S.channelCreateRestricted = !!m.channelCreateRestricted;
  S.msgs.clear();
  S.prevVoiceMembers = null;
  banner(null);
  document.title = S.server.name;
  $("#login").hidden = true;
  $("#app").hidden = false;
  $("#serverName").textContent = S.server.name;
  $("#serverSlogan").textContent = S.server.slogan || "";

  pruneDrafts();
  const initialId = isTextLike(channelById(S.textId)) ? S.textId : textChannels()[0]?.id || S.dms[0]?.id || 0;
  selectText(initialId, S.view !== "text");
  renderAll();
  const recapKey = "z228.recap.2026." + S.nick.toLowerCase();
  if (m.offerRecap && !lsGet(recapKey, "")) {
    send("year-recap");
    S.newsChecked = true;
  } else if (!S.newsChecked) {
    // «Что нового» — один раз за загрузку страницы, только тем, кто бывал тут раньше
    S.newsChecked = true;
    setTimeout(() => maybeShowWhatsNew(S.returning), 600);
  }

  S.readyAt = Date.now();
  S.prevVoiceOf = null;
  if (S.rejoinVoiceId && channelById(S.rejoinVoiceId)) {
    const id = S.rejoinVoiceId;
    S.rejoinVoiceId = 0;
    joinVoice(id, true);
  }
}

function onPresence(users) {
  const previousRoom = myVoiceChannel();
  S.users = users;
  for (const u of users) {
    if (u.quality) S.quality[u.id] = u.quality;
    else if (!u.voiceChannelId) delete S.quality[u.id];
  }
  const meU = S.me && userById(S.me.id);
  const sm = !!(meU && meU.serverMuted);
  if (sm !== voice.serverMuted) {
    voice.serverMuted = sm;
    voice.applyMicGate();
    toast(sm ? "Администратор заглушил ваш микрофон." : "Администратор снял заглушение.", sm ? "error" : "ok");
    renderUserPanel();
  }
  const mine = myVoiceChannel();
  if (mine !== previousRoom) renderHeader();
  const prevOf = S.prevVoiceOf;
  S.prevVoiceOf = new Map(users.map((u) => [u.id, u.voiceChannelId || 0]));
  queueMicrotask(updateVideoSubscriptions);
  // первые секунды после подключения молчим: при перезапуске сервера все переподключаются разом
  if (prevOf && S.settings.voicePing && Date.now() - (S.readyAt || 0) > 8000) {
    const joined = users.some(
      (u) => u.voiceChannelId && u.id !== S.me.id && u.voiceChannelId !== mine && (prevOf.get(u.id) || 0) !== u.voiceChannelId
    );
    if (joined) playSfx("ping");
  }
  if (mine) {
    const ids = voiceMembers(mine).map((u) => u.id);
    voice.syncMembers(ids);
    // звуки входа/выхода собеседников в нашем канале
    if (S.prevVoiceMembers && S.prevVoiceMembers.channel === mine) {
      const prev = S.prevVoiceMembers.ids;
      if (ids.some((id) => !prev.includes(id) && id !== S.me.id)) playSfx("join");
      else if (prev.some((id) => !ids.includes(id) && id !== S.me.id)) playSfx("leave");
    }
    S.prevVoiceMembers = { channel: mine, ids };
  } else {
    S.prevVoiceMembers = null;
  }
  renderChannels();
  renderMembers();
  renderStage();
  renderVoicePanel();
}

// ============================================================ сообщения

function chStore(id) {
  let s = S.msgs.get(id);
  if (!s) {
    s = { list: [], hasMore: true, loading: false, loaded: false };
    S.msgs.set(id, s);
  }
  return s;
}

function requestHistory(channelId, before = 0) {
  const st = chStore(channelId);
  if (st.loading) return;
  st.loading = true;
  send("history", { channelId, before });
}

// ждущие очередную страницу истории канала (переход к старому сообщению)
const historyWaiters = [];
function waitHistory(channelId) {
  return new Promise((res) => {
    historyWaiters.push({ channelId, res });
    setTimeout(() => res(false), 8000);
  });
}

function onHistory(m) {
  for (let i = historyWaiters.length - 1; i >= 0; i--)
    if (historyWaiters[i].channelId === m.channelId) {
      historyWaiters[i].res(true);
      historyWaiters.splice(i, 1);
    }
  const st = chStore(m.channelId);
  st.loading = false;
  st.hasMore = m.hasMore;
  if (!m.before) {
    const pending = st.list.filter((x) => x.pending);
    st.list = [...m.messages, ...pending];
    st.loaded = true;
  } else {
    const have = new Set(st.list.map((x) => x.id));
    st.list = [...m.messages.filter((x) => !have.has(x.id)), ...st.list];
  }
  if (m.channelId === S.textId && S.view === "text") {
    renderMessages({ keepOffset: !!m.before, toBottom: !m.before });
    if (!document.hidden && isAtBottom()) markRead(m.channelId);
  }
}

// список личных переписок; непрочитанные — где последнее сообщение новее прочитанного
function onDms(list, silent) {
  S.dms = list;
  for (const d of list) {
    if (d.lastId > (S.lastRead[d.id] || 0) && !(S.view === "text" && S.textId === d.id) && !S.unread.has(d.id)) {
      S.unread.set(d.id, { count: 1, mentions: 1 });
    }
  }
  if (!silent) {
    renderMembers();
    renderChannels();
    updateTitle();
  }
}

function onNewMessage(msg, nonce, from) {
  const dm = (S.dms || []).find((x) => x.id === msg.channelId);
  if (dm) {
    dm.lastId = Math.max(dm.lastId || 0, msg.id);
    S.dms.sort((a, b) => b.lastId - a.lastId);
  } else if (!S.channels.some((c) => c.id === msg.channelId)) {
    send("dms"); // новая переписка — обновим список
  }
  const st = chStore(msg.channelId);
  if (st.loaded) {
    const i = nonce && from === S.me.id ? st.list.findIndex((x) => x.pending && x.nonce === nonce) : -1;
    if (i >= 0) st.list.splice(i, 1);
    if (!st.list.some((x) => x.id === msg.id)) st.list.push(msg);
  }
  const mine = msg.author === S.me.nickname;
  const active = msg.channelId === S.textId && S.view === "text";
  const atBottom = active && isAtBottom();
  if (!mine) clearTyping(msg.channelId, msg.author);
  if (active && st.loaded) {
    renderMessages({ toBottom: atBottom || mine });
  }
  if ((atBottom && !document.hidden) || mine) {
    markRead(msg.channelId, msg.id);
    if (dm) renderMembers();
  } else {
    const u = S.unread.get(msg.channelId) || { count: 0, mentions: 0 };
    u.count++;
    const mention = !!dm || !S.channels.some((c) => c.id === msg.channelId) || mentionsMe(msg.text, S.me.nickname) || (msg.replyTo && msg.replyTo.author === S.me.nickname);
    if (mention) {
      u.mentions++;
      if (dm || !S.channels.some((c) => c.id === msg.channelId)) {
        if (S.settings.dmSound) sfx("dm");
      } else playSfx("message");
      notify(msg);
    }
    S.unread.set(msg.channelId, u);
    if (active) updateJumpLatest();
    if (dm) renderMembers();
    renderChannels();
    updateTitle();
  }
}

function onMessageUpdate(msg) {
  const draft = S.drafts.get(msg.channelId);
  if (draft?.replyTo?.id === msg.id) draft.replyTo = msg;
  if (S.replyTo?.id === msg.id) setReply(msg, false);
  const st = S.msgs.get(msg.channelId);
  if (!st) return;
  const i = st.list.findIndex((x) => x.id === msg.id);
  if (i < 0) return;
  st.list[i] = msg;
  if (msg.channelId !== S.textId) return;
  const el = $(`.msg[data-id="${msg.id}"]`);
  if (el && S.editingId !== msg.id) {
    const atBottom = isAtBottom();
    el.replaceWith(messageEl(msg, st.list[i - 1]));
    if (atBottom) scrollToBottom();
  }
}

function onMessageDelete(id, channelId) {
  const draft = S.drafts.get(channelId);
  if (draft?.replyTo?.id === id) {
    draft.replyTo = null;
    if (!draft.text && !draft.pending.length) {
      S.drafts.delete(channelId);
      if (isDm(channelId)) renderMembers();
      else renderChannels();
    }
  }
  if (S.replyTo?.id === id) setReply(null);
  const st = S.msgs.get(channelId);
  if (!st) return;
  st.list = st.list.filter((x) => x.id !== id);
  if (channelId === S.textId) renderMessages({});
}

function markRead(channelId, lastId) {
  const st = S.msgs.get(channelId);
  const id = lastId || (st && st.list.length ? st.list[st.list.length - 1].id : 0);
  if (id && typeof id === "number") {
    S.lastRead[channelId] = Math.max(S.lastRead[channelId] || 0, id);
    lsSet("z228.read", S.lastRead);
  }
  if (S.unread.has(channelId)) {
    S.unread.delete(channelId);
    if (channelId === S.textId) updateJumpLatest();
    if (isDm(channelId)) renderMembers();
    renderChannels();
    updateTitle();
  }
}

function updateTitle() {
  let mentions = 0;
  let any = false;
  for (const u of S.unread.values()) {
    mentions += u.mentions;
    if (u.count) any = true;
  }
  document.title = (mentions ? `(${mentions}) ` : any ? "• " : "") + S.server.name;
}

function onTyping(channelId, nick) {
  if (!S.typing.has(channelId)) S.typing.set(channelId, new Map());
  const m = S.typing.get(channelId);
  clearTimeout(m.get(nick));
  m.set(nick, setTimeout(() => clearTyping(channelId, nick), 6000));
  if (channelId === S.textId) renderTyping();
}

function clearTyping(channelId, nick) {
  const m = S.typing.get(channelId);
  if (!m || !m.has(nick)) return;
  clearTimeout(m.get(nick));
  m.delete(nick);
  if (channelId === S.textId) renderTyping();
}

function notify(msg) {
  if (!S.settings.notifications || !document.hidden || !("Notification" in window) || Notification.permission !== "granted") return;
  const ch = channelById(msg.channelId);
  try {
    const n = new Notification(ch && ch.kind === "dm" ? `${msg.author} (личное)` : `${msg.author} (#${ch ? ch.name : ""})`, { body: msg.text || "📎 Вложение", icon: "/logo.png", tag: "z228-" + msg.channelId });
    n.onclick = () => {
      window.focus();
      selectText(msg.channelId);
      n.close();
    };
  } catch {}
}

function playSfx(kind) {
  if (S.settings.sounds) sfx(kind);
}

// ============================================================ навигация

function selectText(id, keepView = false) {
  if (id !== 0 && !isTextLike(channelById(id))) return;
  if (S.textId !== id) switchComposer(id);
  S.textId = id;
  lsSet("z228.lastChannel", id);
  if (!keepView) S.view = "text";
  S.editingId = 0;
  if (id && !chStore(id).loaded) requestHistory(id);
  closeMobileSidebar();
  renderAll();
  renderPending();
  if (S.view === "text") {
    autosize($("#composerInput"));
    renderMessages({ toBottom: true });
    if (id && !document.hidden) markRead(id);
    if (id && !mobileLayout.matches) $("#composerInput").focus();
  }
}

function openStage(id) {
  S.view = "voice";
  S.stageVoiceId = id;
  closeMobileSidebar();
  renderAll();
}

async function joinVoice(id, silent = false, temporary = null) {
  if (!temporary && myVoiceChannel() === id && voice.active) {
    openStage(id);
    return;
  }
  if (!temporary) {
    const ch = channelById(id);
    if (ch?.voiceLockOwnerId) return toast("Вход закрыт.", "error");
    if (ch?.voiceLimit && voiceMembers(id).length >= ch.voiceLimit) return toast("Нет свободных мест.", "error");
    openStage(id);
  }
  if (!rtcConstructor()) {
    send("client-diag", { text: JSON.stringify(rtcDiagnostics()) });
    toast("В этом браузере отключён WebRTC (часто это делают расширения-блокировщики или VPN-расширения). Отключите их для этого сайта или откройте чат в другом браузере.", "error");
    return;
  }
  try {
    await voice.join(id, S.me.id, temporary);
  } catch (e) {
    console.error("voice join", e);
    send("client-diag", { text: JSON.stringify({ error: String(e && (e.stack || e.message || e)), ...rtcDiagnostics() }) });
    toast("Не удалось подключиться к голосу: " + (e.message || e.name), "error");
    voice.leave(false);
    renderAll();
    return;
  }
  if (!silent) playSfx("join");
  send("voice-state", { muted: S.muted, deafened: S.deafened, screen: false });
}

async function rejoinVoice(id) {
  if (!S.ready || !channelById(id)) return;
  try {
    await voice.join(id, S.me.id);
  } catch (e) {
    console.error("voice rejoin", e);
    return;
  }
  send("voice-state", { muted: S.muted, deafened: S.deafened, screen: false });
  renderAll();
}

function leaveVoice() {
  S.rejoinVoiceId = 0;
  if (!voice.active) return;
  voice.leave(true);
  playSfx("leave");
  S.voiceChannelId = 0;
  if (S.view === "voice") S.view = "text";
  renderAll();
}

function toggleMute() {
  if (S.deafened) {
    // как в Discord: включение микрофона снимает и «оглушение»
    S.deafened = false;
    S.muted = false;
    voice.setDeafened(false);
  } else {
    S.muted = !S.muted;
  }
  voice.setMuted(S.muted);
  lsSet("z228.muted", S.muted);
  lsSet("z228.deafened", S.deafened);
  playSfx(S.muted ? "mute" : "unmute");
  send("voice-state", { muted: S.muted, deafened: S.deafened });
  renderUserPanel();
  renderStage();
  desktopStateChanged();
}

function toggleDeafen() {
  S.deafened = !S.deafened;
  voice.setDeafened(S.deafened);
  lsSet("z228.deafened", S.deafened);
  playSfx(S.deafened ? "deafen" : "undeafen");
  send("voice-state", { muted: S.muted, deafened: S.deafened });
  renderUserPanel();
  renderStage();
  desktopStateChanged();
}

async function toggleCamera() {
  if (!voice.active) {
    toast("Сначала подключитесь к голосовому каналу.");
    return;
  }
  if (voice.cameraStream) {
    voice.stopCamera(true);
    send("voice-state", { camera: false });
  } else {
    const ok = await voice.startCamera();
    if (ok) send("voice-state", { camera: true });
  }
  renderVoicePanel();
  renderStage();
}

async function toggleScreen() {
  if (!voice.active) {
    toast("Сначала подключитесь к голосовому каналу.");
    return;
  }
  if (voice.screenStream) {
    voice.stopScreen(true);
    send("voice-state", { screen: false });
  } else {
    const ok = await voice.startScreen(S.settings.screenQuality);
    if (ok) {
      send("voice-state", { screen: true });
      if (S.settings.screenAudio && !voice.screenAudioTrack()) toast("Трансляция без звука. При выборе источника включите передачу аудио.");
    }
  }
  renderVoicePanel();
  renderStage();
}

// ============================================================ рендер: каналы

function renderAll() {
  const returningToChat = $("#chatView").hidden && S.view === "text";
  renderChannels();
  renderHeader();
  renderUserPanel();
  renderVoicePanel();
  renderMembers();
  $("#chatView").hidden = S.view !== "text";
  $("#stageView").hidden = S.view !== "voice";
  renderStage();
  renderComposerState();
  if (returningToChat) {
    renderMessages({ toBottom: true });
    if (S.textId && !document.hidden) markRead(S.textId);
  }
  updateVideoSubscriptions();
}

// ---------- какое видео нам слать ----------
// Сервер пересылает видео только по подписке: камеры — когда открыт экран нашего голосового канала,
// трансляции — только после «Смотреть». Пока вкладка свёрнута (например, вы в игре), видео не приходит
// совсем: так браузер не тратит процессор и сеть на декодирование того, что никто не видит.
let lastVideoSubs = "";

function updateVideoSubscriptions() {
  if (!voice.active || !voice.joinId || !S.me) {
    lastVideoSubs = "";
    return;
  }
  for (const id of [...S.watching]) {
    const u = userById(id);
    if (!u || !u.screen || u.voiceChannelId !== voice.channelId) S.watching.delete(id);
  }
  const keys = [];
  const visible = S.view === "voice" && S.stageVoiceId === voice.channelId && !document.hidden;
  if (visible) {
    for (const u of voiceMembers(voice.channelId)) {
      if (u.id === S.me.id) continue;
      if (u.camera) keys.push(u.id + "/camera");
      if (u.screen && S.watching.has(u.id)) keys.push(u.id + "/screen");
    }
  }
  keys.sort();
  const sig = voice.joinId + "|" + keys.join(",");
  if (sig === lastVideoSubs) return;
  lastVideoSubs = sig;
  voice.applyAllVolumes();
  send("video-subscribe", { keys, joinId: voice.joinId });
}

const DRAG_TYPE = "text/z228-user";

const collapsed = lsGet("z228.collapsed", {});

function channelSection(key, label, ...actions) {
  const section = h("section.channel-section");
  const list = h("div.channel-section-list", { id: "channel-list-" + key });
  const toggle = h("button.channel-section-toggle", {
    type: "button", id: key, "aria-controls": list.id,
    onclick: () => {
      collapsed[key] = !collapsed[key];
      lsSet("z228.collapsed", collapsed);
      sync();
    },
  }, h("span.cat-chevron", { html: icon("chevron", 14) }), label);
  const sync = () => {
    list.hidden = !!collapsed[key];
    toggle.setAttribute("aria-expanded", String(!list.hidden));
  };
  sync();
  section.append(h("div.channel-section-heading", null, toggle, actions), list);
  return { section, list };
}

function renderChannels() {
  const root = $("#channels");
  const focusedFolder = document.activeElement?.id;
  root.innerHTML = "";
  const addBtn = (kind) => (kind === "voice" || canCreateChannels()) ? h("button.icon-btn", {
    type: "button",
    title: kind === "text" ? "Создать текстовый канал" : "Создать голосовой канал",
    html: icon("plus", 16),
    onclick: (e) => {
      e.stopPropagation();
      if (kind === "text") return createChannelDialog(kind);
      popover(h("div.ctx-menu", null, menuItem("Временная комната", () => roomDialog()),
        canCreateChannels() ? menuItem("Постоянный канал", () => createChannelDialog("voice")) : null),
        e.currentTarget, { side: "bottom" });
    },
  }) : null;

  for (const folder of S.folders || []) {
    const key = `folder-${folder.id}`;
    const label = h("span.folder-label", null,
      h("span.folder-title", null, h("span.folder-name", null, folder.name), folder.access ? channelLock() : null),
      channelRoleTags(folder));
    const add = canCreateChannels() ? h("button.icon-btn", {
      type: "button", id: `${key}-add`, title: "Создать канал в папке",
      "aria-label": `Создать канал в папке «${folder.name}»`, html: icon("plus", 16),
      onclick: () => createChannelDialog("text", folder),
    }) : null;
    const manage = can("admin") ? h("button.icon-btn", {
      type: "button", id: `${key}-menu`, title: "Настройки папки",
      "aria-label": `Настройки папки «${folder.name}»`, html: icon("more", 18),
      onclick: (e) => folderMenu(folder, e.currentTarget),
    }) : null;
    const { section, list } = channelSection(key, label, add, manage);
    const channels = S.channels.filter((ch) => ch.folderId === folder.id);
    for (const ch of channels.filter((ch) => ch.kind === "text")) renderTextChannel(list, ch);
    for (const ch of channels.filter((ch) => ch.kind === "voice")) renderVoiceChannel(list, ch);
    if (!channels.length) list.append(h("p.folder-empty", null, "Нет каналов"));
    root.append(section);
  }
  const texts = channelSection("text", "Текстовые каналы", addBtn("text"));
  const voices = channelSection("voice", "Голосовые каналы", addBtn("voice"));
  for (const ch of textChannels()) if (!ch.folderId) renderTextChannel(texts.list, ch);
  for (const ch of voiceChannels()) if (!ch.folderId) renderVoiceChannel(voices.list, ch);
  root.append(texts.section, voices.section);
  if (focusedFolder?.startsWith("folder-")) document.getElementById(focusedFolder)?.focus({ preventScroll: true });
}

function draftIcon(id) {
  if (!S.drafts.has(id)) return null;
  return h("span.draft-icon", { html: icon("edit", 16), title: "Черновик", role: "img", "aria-label": "Черновик" });
}

function renderTextChannel(root, ch) {
  const u = S.unread.get(ch.id);
  const sel = S.view === "text" && S.textId === ch.id;
  root.append(
    h(
      "button.channel" + (sel ? ".selected" : "") + (u && u.count && !sel ? ".unread" : ""),
      {
        "aria-current": sel ? "true" : null,
        onclick: () => selectText(ch.id),
        oncontextmenu: (e) => channelMenu(e, ch),
      },
      draftIcon(ch.id) || h("span", { html: icon("hash", 20) }),
      h("span.name", null, ch.name),
      ch.access ? channelLock() : null,
      u && u.mentions ? h("span.badge", null, u.mentions) : null
    )
  );
}

function renderVoiceChannel(root, ch) {
  const joined = myVoiceChannel() === ch.id;
  const sel = S.view === "voice" && S.stageVoiceId === ch.id;
  root.append(
    h(
      "button.channel" + (sel ? ".selected" : "") + (joined ? ".joined" : ""),
      {
        "aria-current": sel ? "true" : null,
        onclick: () => joinVoice(ch.id),
        oncontextmenu: (e) => channelMenu(e, ch),
        title: joined ? "Вы подключены к этому каналу" : "Подключиться",
        // сюда можно перетащить участника из другого голосового канала
        ondragover: (e) => {
          if (!e.dataTransfer.types.includes(DRAG_TYPE)) return;
          e.preventDefault();
          e.dataTransfer.dropEffect = "move";
          e.currentTarget.classList.add("drop-target");
        },
        ondragleave: (e) => e.currentTarget.classList.remove("drop-target"),
        ondrop: (e) => {
          e.currentTarget.classList.remove("drop-target");
          const userId = e.dataTransfer.getData(DRAG_TYPE);
          if (!userId) return;
          e.preventDefault();
          const u = userById(userId);
          if (!u || u.voiceChannelId === ch.id) return;
          if (userId === S.me.id) joinVoice(ch.id);
          else send("move-voice", { sessionId: userId, id: ch.id });
        },
      },
      h("span", { html: icon("speaker", 20) }),
      h("span.name", null, ch.name),
      ch.voiceLimit ? h("small", null, voiceMembers(ch.id).length + "/" + ch.voiceLimit) : null,
      ch.access || ch.voiceLockOwnerId ? channelLock() : null
    )
  );
  const members = voiceMembers(ch.id);
  if (members.length) {
    const ul = h("ul.voice-users");
    for (const u of members) {
      ul.append(
        h(
          "li.voice-user",
          {
            onclick: (e) => userMenu(e, u),
            oncontextmenu: (e) => userMenu(e, u),
            // админ таскает кого угодно, остальные — только себя
            draggable: can("mute") || u.id === S.me.id ? "true" : null,
            title: can("mute") || u.id === S.me.id ? "Перетащите в другой голосовой канал" : null,
            ondragstart: (e) => {
              e.dataTransfer.setData(DRAG_TYPE, u.id);
              e.dataTransfer.effectAllowed = "move";
              document.body.classList.add("dragging-user");
            },
            ondragend: () => {
              document.body.classList.remove("dragging-user");
              $$(".drop-target").forEach((el) => el.classList.remove("drop-target"));
            },
          },
          avatarFor(u, 24),
          h("span.name", null, u.nickname),
          h(
            "span.flags",
            null,
            u.screen ? h("span.live-badge", null, "В ЭФИРЕ") : null,
            u.camera ? h("span", { html: icon("camera", 16), title: "Камера включена" }) : null,
            u.serverMuted ? h("span", { html: icon("micOff", 16), title: "Заглушён администратором", style: { color: "var(--danger)" } }) : null,
            u.serverHum ? h("span", { html: icon("speaker", 16), title: "Включено мычание" }) : null,
            u.deafened ? h("span", { html: icon("headphonesOff", 16), title: "Звук выключен" }) : u.muted && !u.serverMuted ? h("span", { html: icon("micOff", 16), title: "Микрофон выключен" }) : null,
            S.localMutes[u.nickname.toLowerCase()] ? h("span", { html: icon("speaker", 16), title: "Заглушён вами", style: { opacity: 0.5 } }) : null,
            qualityEl(u.id)
          )
        )
      );
    }
    root.append(ul);
  }
}

function avatarFor(u, size) {
  const a = avatar(u.nickname, size);
  a.dataset.speak = u.id;
  if (S.speaking.has(u.id)) a.classList.add("speaking");
  return a;
}

function renderHeader() {
  const active = channelById(S.textId);
  const invite = $("#voiceInviteBtn");
  invite.hidden = S.view !== "text" || active?.kind !== "dm" || !myVoiceChannel();
  invite.onclick = invite.hidden ? null : () => send("voice-invite", { name: active.peer });
  if (S.view === "voice") {
    const ch = channelById(S.stageVoiceId);
    $("#headerIcon").innerHTML = icon("speaker", 22);
    $("#pinsBtn").hidden = true;
    $("#headerTitle").textContent = ch ? ch.name : "";
    $("#headerTopic").textContent = "";
  } else {
    const ch = channelById(S.textId);
    $("#headerIcon").innerHTML = ch && ch.kind === "dm" ? '<span class="dm-at">@</span>' : icon("hash", 22);
    $("#pinsBtn").hidden = !isTextLike(ch);
    $("#headerTitle").textContent = ch ? ch.name : "";
    $("#headerTopic").textContent = "";
  }
}

function renderUserPanel() {
  if (!S.me) return;
  const meAv = $("#meAvatar");
  meAv.innerHTML = "";
  const wrap = h("span.avatar-wrap", null, avatarFor({ id: S.me.id, nickname: S.me.nickname }, 32), h("span.status-dot"));
  meAv.append(wrap);
  $("#meName").textContent = S.me.nickname;
  $("#meStatus").textContent = S.admin ? "Админ · в сети" : "В сети";
  const micOff = S.muted || S.deafened || voice.serverMuted;
  $("#micBtn").classList.toggle("off", micOff);
  $("#micBtn").title = micOff ? "Включить микрофон (Ctrl+Shift+M)" : "Выключить микрофон (Ctrl+Shift+M)";
  $("#deafBtn").classList.toggle("off", S.deafened);
  $("#deafBtn").title = S.deafened ? "Включить звук (Ctrl+Shift+D)" : "Выключить звук (Ctrl+Shift+D)";
  $("#stMic").innerHTML = icon(micOff ? "micOff" : "mic", 24);
  $("#stMic").classList.toggle("off", micOff);
  $("#stDeaf").innerHTML = icon(S.deafened ? "headphonesOff" : "headphones", 24);
  $("#stDeaf").classList.toggle("off", S.deafened);
}

function renderVoicePanel() {
  desktopStateChanged();
  const panel = $("#voicePanel");
  const chId = voice.active ? voice.channelId : 0;
  panel.hidden = !chId;
  if (!chId) return;
  const ch = channelById(chId);
  const st = $("#voiceStatus");
  const label = {
    connecting: "Подключение к RTC…",
    connected: "Голосовая связь подключена",
    failed: "Нет соединения",
    disconnected: "Отключено",
  }[S.voiceState];
  const lvl = S.voiceState === "connected" ? qualityLevel(S.myStats) : 0;
  st.className =
    "voice-status" +
    (S.voiceState === "failed" ? " bad" : S.voiceState !== "connected" ? "" : lvl === 1 ? " bad" : lvl === 2 ? " warn" : " ok");
  $("#voiceStatusText").textContent = label || S.voiceState;
  st.title = "Нажмите, чтобы посмотреть качество связи";
  const rtt = S.myStats && S.myStats.rtt != null ? S.myStats.rtt : S.ping;
  $("#voiceChannelLink").textContent = (ch ? ch.name : "") + " / " + S.server.name + (rtt && S.voiceState === "connected" ? ` · ${rtt} мс` : "");
  $("#vpScreen").classList.toggle("active", !!voice.screenStream);
  $("#vpCamera").classList.toggle("active", !!voice.cameraStream);
  $("#stCamera").classList.toggle("active", !!voice.cameraStream);
  $("#stScreen").classList.toggle("active", !!voice.screenStream);
}

function renderMembers() {
  const root = $("#members");
  root.innerHTML = "";
  root.append(h("div.members-mobile-header.only-mobile", null, h("strong", null, "Участники"),
    h("button.icon-btn.drawer-close", {
      type: "button", "aria-label": "Закрыть список участников", html: icon("close", 20),
      onclick: () => setMobileDrawer(""),
    })));
  // как в Discord: группы по ролям (в порядке ролей), без роли — «В сети»
  const roleOf = (u) => (S.roles || []).find((r) => r.id === (S.userRoles || {})[u.nickname.toLowerCase()]);
  const conversations = new Map((S.dms || []).map(d => [d.peer.toLowerCase(), d]));
  const dm = u => conversations.get(u.nickname.toLowerCase());
  const unread = u => S.unread.get(dm(u)?.id)?.count || 0;
  const priority = (a, b) => Number(!!unread(b)) - Number(!!unread(a)) || (dm(b)?.lastId || 0) - (dm(a)?.lastId || 0);
  const badge = u => unread(u) ? h("span.badge", { title: "Непрочитанные ЛС" }, unread(u)) : null;
  const open = u => {
    if (u.nickname.toLowerCase() === S.nick.toLowerCase() || u.nickname === S.bot) return;
    setMobileDrawer("");
    send("dm-open", { name: u.nickname });
  };
  const section = (title, list, color) => {
    if (!list.length) return;
    root.append(h("div.category", null, h("span", null, `${title} — ${list.length}`)));
    for (const u of list.sort(priority)) {
      const ch = u.voiceChannelId ? channelById(u.voiceChannelId) : null;
      root.append(
        h(
          "button.member",
          { onclick: () => open(u), oncontextmenu: (e) => userMenu(e, u) },
          h("span.avatar-wrap", null, avatarFor(u, 32), h("span.status-dot")),
          h(
            "span.name",
            color ? { style: { color } } : null,
            u.nickname,
            ch ? h("span.sub", null, (u.screen ? "🔴 Стримит в " : "🔊 ") + ch.name) : null
          ),
          draftIcon(dm(u)?.id), badge(u),
          u.admin ? h("span.crown", { html: icon("crown", 14), title: "Администратор" }) : null
        )
      );
    }
  };
  const members = onlineMembers();
  for (const r of S.roles || []) section(r.name, members.filter((u) => roleOf(u) === r), r.color);
  section("В сети", members.filter((u) => !roleOf(u)));

  // кто бывал на сервере, но сейчас не в сети
  const online = new Set(S.users.map((u) => u.nickname.toLowerCase()));
  const known = new Map((S.members || []).map(m => [m.nickname.toLowerCase(), m]));
  const off = [...known.values()].filter(m => !online.has(m.nickname.toLowerCase()) && m.nickname !== S.bot)
    .sort(priority).filter((m, i) => i < 60 || conversations.has(m.nickname.toLowerCase()));
  if (!off.length) return;
  root.append(h("div.category", null, h("span", null, `Не в сети — ${off.length}`)));
  for (const m of off) {
    const r = roleOf(m);
    root.append(
      h(
        "button.member.offline",
        { onclick: () => open(m), oncontextmenu: (e) => userMenuByNick(e, m.nickname), title: m.lastSeen ? fmtFull(m.lastSeen) : "Не в сети" },
        h("span.avatar-wrap", null, avatar(m.nickname, 32)),
        h("span.name", r ? { style: { color: r.color } } : null, m.nickname, m.lastSeen ? h("span.sub", null, "был(а) " + agoText(m.lastSeen)) : null),
        draftIcon(dm(m)?.id), badge(m)
      )
    );
  }
}

// ---------- индикатор качества связи ----------

const BARS = "<i></i><i></i><i></i>";

function qualityText(q) {
  if (!q) return "Нет данных о связи";
  const lvl = qualityLevel({ rtt: q.rtt, downLoss: q.loss });
  const word = ["", "Плохая связь", "Связь так себе", "Хорошая связь"][lvl];
  return `${word}: пинг ${q.rtt} мс, потери ${q.loss}%` + (q.jitter ? `, джиттер ${q.jitter} мс` : "");
}

function qualityEl(userId) {
  const el = h("span.qbars", { dataset: { q: userId } });
  fillQuality(el, S.quality[userId]);
  return el;
}

function fillQuality(el, q) {
  const lvl = q ? qualityLevel({ rtt: q.rtt, downLoss: q.loss }) : 0;
  el.className = "qbars q" + lvl;
  el.hidden = !q;
  el.title = qualityText(q);
  el.innerHTML = BARS;
}

function updateQualityEls(userId) {
  for (const el of $$(`.qbars[data-q="${userId}"]`)) fillQuality(el, S.quality[userId]);
}

let qualityPop = null;
function qualityPopoverOpen() {
  return qualityPop && qualityPop.isConnected;
}

function showQualityDetails(anchor) {
  const st = S.myStats;
  const row = (k, v) => h("div.q-row", null, h("span.muted", null, k), h("b", null, v));
  const fmt = (v, unit) => (v == null ? "—" : v + unit);
  const lvl = qualityLevel(st);
  const body = h(
    "div.q-details",
    null,
    h("div.q-title", null, h("span.qbars.q" + lvl, { html: BARS }), ["Нет данных", "Плохая связь", "Связь так себе", "Хорошая связь"][lvl]),
    row("Пинг до сервера", fmt(st && st.rtt, " мс")),
    row("Потери (приём)", fmt(st && st.downLoss, "%")),
    row("Потери (передача)", fmt(st && st.upLoss, "%")),
    row("Джиттер", fmt(st && st.jitter, " мс")),
    row("Входящий поток", fmt(st && st.kbpsIn, " кбит/с")),
    row("Исходящий поток", fmt(st && st.kbpsOut, " кбит/с")),
    row("Соединение", st && st.proto ? st.proto.toUpperCase() + (st.proto === "tcp" ? " (запасной путь, UDP закрыт)" : "") : "—"),
    h("p.muted.small", { style: { margin: "8px 0 0" } }, "Обновляется каждые 3 секунды. Полоски у участников показывают, какая связь у них.")
  );
  if (qualityPopoverOpen() && !anchor) {
    qualityPop.firstChild.replaceWith(body);
    return;
  }
  qualityPop = popover(body, anchor || $("#voiceStatus"), { side: "top" });
}

// ============================================================ рендер: чат

const GROUP_MS = 7 * 60 * 1000;

function grouped(m, prev) {
  return prev && !prev.system && prev.author === m.author && !m.replyTo && m.createdAt - prev.createdAt < GROUP_MS && sameDay(prev.createdAt, m.createdAt);
}

function knownNicks() {
  const s = new Set(S.users.map((u) => u.nickname));
  const st = S.msgs.get(S.textId);
  if (st) for (const m of st.list) s.add(m.author);
  return [...s];
}

function messageEl(m, prev) {
  const head = !grouped(m, prev);
  const mine = S.me && m.author === S.me.nickname;
  const mentioned = !mine && (mentionsMe(m.text, S.me.nickname) || (m.replyTo && m.replyTo.author === S.me.nickname));
  const el = h("div.msg" + (head ? ".head" : "") + (mentioned ? ".mentioned" : "") + (m.pending ? ".pending" : "") + (m.replyTo ? ".has-reply" : ""), {
    dataset: { id: m.id },
    oncontextmenu: (e) => !m.pending && messageMenu(e, m),
  });

  if (head) {
    if (m.replyTo) {
      el.append(
        h(
          "div.msg-reply",
          { onclick: () => jumpTo(m.replyTo.id) },
          avatar(m.replyTo.author, 16),
          h("b", null, "@" + m.replyTo.author),
          h("span", { html: m.replyTo.text ? renderMarkdown(m.replyTo.text.split("\n")[0], { copyCode: false }) : "<i>вложение</i>" })
        )
      );
    }
    const av = avatar(m.author, 40);
    av.onclick = (e) => userMenuByNick(e, m.author);
    el.append(
      av,
      h(
        "div.msg-header",
        null,
        h("span.msg-author", { style: { color: avatarColorText(m.author) }, onclick: (e) => userMenuByNick(e, m.author) }, m.author),
        m.author === S.bot ? h("span.bot-tag", null, "БОТ") : null,
        h("span.msg-time", { title: fmtFull(m.createdAt) }, fmtStamp(m.createdAt)),
        m.pinned ? h("span.msg-pin", { title: `Закрепил(а) ${m.pinned.by}`, html: icon("pin", 13) }) : null
      )
    );
  } else {
    el.append(h("span.msg-side-time", { title: fmtFull(m.createdAt) }, fmtTime(m.createdAt)));
  }

  if (S.editingId === m.id) {
    el.append(editorEl(m));
  } else if (m.text && !m.voiceInvite) {
    const t = h("div.msg-text" + (isEmojiOnly(m.text) ? ".jumbo" : ""), { html: renderMarkdown(m.text, { nicknames: knownNicks(), me: S.me.nickname }) });
    if (m.editedAt) t.append(h("span.msg-edited", { title: fmtFull(m.editedAt) }, "(изменено)"));
    el.append(t);
  }

  if (m.voiceInvite) el.append(voiceInviteCard(m.voiceInvite));
  if (m.poll) el.append(pollEl(m));
  if (m.attachments && m.attachments.length) el.append(attachmentsEl(m.attachments));
  if (m.embeds && m.embeds.length && S.editingId !== m.id) el.append(embedsEl(m.embeds));

  const reacts = Object.entries(m.reactions || {}).filter(([, who]) => who.length);
  if (reacts.length) {
    el.append(
      h(
        "div.reactions",
        null,
        reacts.map(([emoji, who]) =>
          h(
            "button.reaction" + (who.includes(S.me.nickname) ? ".mine" : ""),
            { onclick: () => send("react", { id: m.id, emoji }), "data-tip": who.join(", ") + " — " + emoji },
            h("span", null, emoji),
            h("span.count", null, who.length)
          )
        )
      )
    );
  }

  if (!m.pending && S.editingId !== m.id) {
    const actions = h("div.msg-actions");
    for (const e of QUICK_REACTIONS.slice(0, 3)) {
      actions.append(h("button.icon-btn", { title: "Реакция " + e, onclick: () => send("react", { id: m.id, emoji: e }), style: { fontSize: "18px" } }, e));
    }
    actions.append(
      h("button.icon-btn", { title: "Добавить реакцию", html: icon("smile", 20), onclick: (e) => emojiPicker(e.currentTarget, (emoji) => send("react", { id: m.id, emoji }), el) }),
      h("button.icon-btn", { title: "Ответить", html: icon("reply", 20), onclick: () => setReply(m) })
    );
    if (mine && !m.poll && !m.voiceInvite) actions.append(h("button.icon-btn", { title: "Изменить", html: icon("edit", 20), onclick: () => startEdit(m.id) }));
    if (mine || (can("messages") && !isDm(m.channelId))) actions.append(h("button.icon-btn.danger", { title: "Удалить", html: icon("trash", 20), onclick: (e) => confirmDelete(m, e.shiftKey) }));
    el.append(actions);
    el.append(h("button.icon-btn.only-mobile.msg-more", {
      type: "button", "aria-label": "Действия с сообщением", html: icon("more", 18),
      onclick: (e) => messageMenu(e, m, e.currentTarget),
    }));
  }
  return el;
}

// ---------- опросы ----------

function pollEl(m) {
  const p = m.poll;
  const total = new Set(p.options.flatMap((o) => o.votes.map((v) => v.toLowerCase()))).size;
  const max = Math.max(1, ...p.options.map((o) => o.votes.length));
  const me = S.me.nickname.toLowerCase();
  const voted = p.options.some((o) => o.votes.some((v) => v.toLowerCase() === me));
  return h(
    "div.poll",
    null,
    h("div.poll-q", null, h("span", { html: icon("poll", 18) }), h("span", null, p.question)),
    h(
      "div.poll-opts",
      null,
      p.options.map((o, i) => {
        const mineVote = o.votes.some((v) => v.toLowerCase() === me);
        const pct = total ? Math.round((o.votes.length / total) * 100) : 0;
        return h(
          "button.poll-opt" + (mineVote ? ".mine" : "") + (o.votes.length === max && o.votes.length ? ".lead" : ""),
          { onclick: () => !m.pending && send("poll-vote", { id: m.id, option: i }), title: o.votes.length ? o.votes.join(", ") : "Пока никто" },
          h("i.poll-fill", { style: { width: (voted ? pct : 0) + "%" } }),
          h("span.poll-check", null, mineVote ? "✓" : ""),
          h("span.poll-text", null, o.text),
          voted ? h("span.poll-pct", null, `${pct}% · ${o.votes.length}`) : null
        );
      })
    ),
    h("div.poll-foot", null, `${total} ${plural(total, "голос", "голоса", "голосов")}` + (p.multi ? " · можно выбрать несколько" : "") + (voted ? "" : " · проголосуйте, чтобы увидеть результаты"))
  );
}

function plural(n, one, few, many) {
  const a = n % 10;
  const b = n % 100;
  if (a === 1 && b !== 11) return one;
  if (a >= 2 && a <= 4 && (b < 12 || b > 14)) return few;
  return many;
}

function pollDialog() {
  const chId = S.textId;
  const q = h("input.input", { placeholder: "Например: во что катаем вечером?", maxlength: 300 });
  const list = h("div.poll-edit");
  let multi = false;
  const addOpt = (val = "") => {
    if (list.children.length >= 10) return;
    const inp = h("input.input", { placeholder: `Вариант ${list.children.length + 1}`, maxlength: 120, value: val });
    const row = h(
      "div.poll-edit-row",
      null,
      inp,
      h("button.icon-btn", {
        html: icon("close", 16),
        title: "Убрать",
        onclick: () => {
          if (list.children.length > 2) row.remove();
        },
      })
    );
    inp.addEventListener("keydown", (e) => {
      if (e.key === "Enter" && !e.shiftKey && inp === list.lastElementChild?.querySelector("input") && inp.value.trim() && list.children.length < 10) {
        e.preventDefault();
        e.stopPropagation();
        addOpt();
        list.lastElementChild.querySelector("input").focus();
      }
    });
    list.append(row);
  };
  addOpt();
  addOpt();
  modal({
    title: "Опрос",
    body: [
      h("label.field", null, h("span", null, "Вопрос"), q),
      h("div.label", { style: { margin: "14px 0 6px" } }, "Варианты"),
      list,
      h("button.btn.btn-link", { onclick: () => addOpt(), style: { padding: "6px 0" } }, "+ Добавить вариант"),
      toggleRow("Можно выбрать несколько", "", false, (v) => (multi = v)),
    ],
    okText: "Опубликовать",
    onOk: () => {
      const opts = [...list.querySelectorAll("input")].map((x) => x.value.trim()).filter(Boolean);
      if (!q.value.trim()) return toast("Напишите вопрос.", "error"), false;
      if (opts.length < 2) return toast("Нужно хотя бы два варианта.", "error"), false;
      send("poll-create", { channelId: chId, text: q.value.trim(), keys: opts, value: multi, nonce: randomId(8) });
    },
  });
}

// ---------- превью ссылок ----------

function embedsEl(list) {
  const box = h("div.embeds");
  for (const e of list) {
    if (e.kind === "image") {
      const img = h("img.embed-image", { src: e.image, loading: "lazy", referrerpolicy: "no-referrer", alt: "" });
      img.onerror = () => img.remove();
      img.onload = onChatImageLoad;
      img.onclick = () => openLightbox({ url: e.image, name: e.url.split("/").pop() }, img);
      box.append(img);
      continue;
    }
    const card = h("div.embed", { style: e.color ? { borderLeftColor: e.color } : null });
    if (e.site) card.append(h("div.embed-site", null, e.site));
    if (e.title) card.append(h("a.embed-title", { href: e.url, target: "_blank", rel: "noopener noreferrer" }, e.title));
    if (e.description && e.kind !== "video") card.append(h("div.embed-desc", null, e.description));
    if (e.kind === "video" && e.videoId) {
      const thumb = h(
        "div.embed-video",
        {
          onclick: () => {
            const src = `https://www.youtube-nocookie.com/embed/${encodeURIComponent(e.videoId)}?autoplay=1`;
            thumb.replaceWith(h("iframe.embed-player", { src, allow: "autoplay; encrypted-media; picture-in-picture; fullscreen", allowfullscreen: true, referrerpolicy: "strict-origin-when-cross-origin" }));
          },
          title: "Смотреть здесь",
        },
        h("img", { src: e.image, loading: "lazy", referrerpolicy: "no-referrer", alt: "" }),
        h("span.embed-play", { html: icon("play", 56) })
      );
      card.append(thumb);
    } else if (e.image) {
      const img = h("img.embed-thumb", { src: e.image, loading: "lazy", referrerpolicy: "no-referrer", alt: "" });
      img.onerror = () => img.remove();
      img.onload = onChatImageLoad;
      img.onclick = () => openLightbox({ url: e.image, name: e.title || "" }, img);
      card.append(img);
    }
    box.append(card);
  }
  return box;
}

// ---------- закреплённые ----------

function compactMsgEl(m, { onJump, extra } = {}) {
  const body = h("div.cmsg-body");
  if (m.text) body.append(h("div.cmsg-text", { html: renderMarkdown(m.text, { nicknames: knownNicks(), me: S.me.nickname }) }));
  if (m.poll) body.append(h("div.cmsg-text.muted", null, "📊 " + m.poll.question));
  if (m.attachments && m.attachments.length) body.append(h("div.cmsg-text.muted", null, "📎 " + m.attachments.map((a) => a.name).join(", ")));
  return h(
    "div.cmsg" + (onJump ? ".jumpable" : ""),
    {
      // клик по карточке — перейти к сообщению (но не по ссылкам и кнопкам внутри)
      onclick: (e) => onJump && !e.target.closest("a, button, .md-spoiler") && onJump(),
      title: onJump ? "Перейти к сообщению" : null,
    },
    avatar(m.author, 32),
    h(
      "div.cmsg-main",
      null,
      h("div.cmsg-head", null, h("b", { style: { color: avatarColorText(m.author) } }, m.author), h("span.muted.small", null, fmtStamp(m.createdAt)), extra || null),
      body
    ),
    h("div.cmsg-actions", null, onJump ? h("button.btn.btn-sm", { onclick: onJump }, "Перейти") : null)
  );
}

function openPins(anchor) {
  if (layerAnchor === anchor && $("#layer").children.length) return closeLayer();
  const chId = S.textId;
  const list = h("div.pins-list", null, h("p.muted", { style: { padding: "12px" } }, "Загружаю…"));
  const pop = popover(h("div.pins-pop", null, h("div.pins-head", null, h("span", { html: icon("pin", 18) }), "Закреплённые сообщения"), list), anchor, { side: "bottom" });
  pop.style.left = Math.max(8, anchor.getBoundingClientRect().right - pop.offsetWidth) + "px";
  S.pinsChannel = chId;
  S.onPins = (msgs) => {
    if (!list.isConnected) return (S.onPins = null);
    list.innerHTML = "";
    if (!msgs.length) {
      list.append(h("div.pins-empty", null, h("div", { style: { fontSize: "34px" } }, "📌"), h("p", null, "Здесь пока ничего не закреплено."), h("p.muted.small", null, "Правый клик по сообщению → «Закрепить».")));
      return;
    }
    for (const m of msgs)
      list.append(
        compactMsgEl(m, {
          onJump: () => (closeLayer(), jumpToMessage(m.channelId, m.id)),
          extra: h("button.icon-btn.cmsg-x", { html: icon("close", 14), title: "Открепить", onclick: () => send("pin", { id: m.id, value: false }) }),
        })
      );
  };
  send("pins", { channelId: chId });
}

// ---------- поиск ----------

function channelLabel(id) {
  const ch = channelById(id);
  if (ch) return "#" + ch.name;
  const d = (S.dms || []).find((x) => x.id === id);
  return d ? "@" + d.peer : "";
}

// «от:Вася текст» / «from:Вася текст» — искать сообщения Васи
function parseSearch(raw) {
  let text = raw.trim();
  let author = "";
  const m = text.match(/(?:^|\s)(?:от|from):(?:"([^"]+)"|(\S+))/i);
  if (m) {
    author = m[1] || m[2];
    text = (text.slice(0, m.index) + " " + text.slice(m.index + m[0].length)).trim();
  }
  return { text, author };
}

function highlight(el, q) {
  if (!q) return el;
  const needle = q.toLowerCase();
  const walk = document.createTreeWalker(el, NodeFilter.SHOW_TEXT);
  const nodes = [];
  while (walk.nextNode()) nodes.push(walk.currentNode);
  for (const n of nodes) {
    const t = n.nodeValue;
    const i = t.toLowerCase().indexOf(needle);
    if (i < 0) continue;
    const mark = h("mark", null, t.slice(i, i + q.length));
    const rest = document.createTextNode(t.slice(i + q.length));
    n.nodeValue = t.slice(0, i);
    n.after(mark, rest);
  }
  return el;
}

function openSearch(raw) {
  const { text, author } = parseSearch(raw);
  if (!text && !author) return;
  let scope = S.searchScope || "all";
  const panel = $("#searchPanel") || h("section.search-panel#searchPanel", { "aria-label": "Результаты поиска" });
  if (!panel.isConnected) $("#main").append(panel);
  const results = h("div.search-results", null, h("p.search-status", { role: "status" }, "Поиск…"));
  const nonce = randomId(8);
  const run = () => send("search", { text, name: author, channelId: scope === "here" ? S.textId : 0, nonce });
  const scopeBtn = (id, label) =>
    h(
      "button.stats-tab" + (scope === id ? ".sel" : ""),
      {
        onclick: () => {
          scope = S.searchScope = id;
          openSearch(raw);
        },
      },
      label
    );
  panel.innerHTML = "";
  panel.append(
    h(
      "div.search-head",
      null,
      h("div.search-title", null, author ? `Сообщения ${author}` + (text ? ` про «${text}»` : "") : `«${text}»`),
      h("button.icon-btn", { html: icon("close", 18), title: "Закрыть (Esc)", onclick: closeSearch })
    ),
    h("div.search-scope", null, scopeBtn("all", "Везде"), S.textId ? scopeBtn("here", "В этом канале") : null),
    results
  );
  S.onSearch = (m) => {
    if (m.nonce !== nonce || !results.isConnected) return;
    results.innerHTML = "";
    if (!m.messages.length) {
      results.append(h("p.search-status", { role: "status" }, "Ничего не найдено"),
        h("p.search-status", null, "Для поиска по автору добавь ", h("code", null, "от:ник")));
      return;
    }
    results.append(h("p.search-status", { role: "status" }, m.messages.length >= 50 ? "Последние 50 результатов" : `Найдено: ${m.messages.length}`));
    for (const msg of m.messages) {
      const row = compactMsgEl(msg, { onJump: () => jumpToMessage(msg.channelId, msg.id), extra: h("span.search-ch", null, channelLabel(msg.channelId)) });
      highlight(row.querySelector(".cmsg-body"), text);
      results.append(row);
    }
  };
  run();
}

function closeSearch() {
  const p = $("#searchPanel");
  if (p) p.remove();
  S.onSearch = null;
}

function avatarColorText(nick) {
  return avatarColor(nick);
}

function channelLock() {
  return h("span.channel-lock", { html: icon("lock", 14), title: "Ограниченный доступ", "aria-label": "Ограниченный доступ" });
}

function roleTag(role) {
  const tag = h("span.channel-role-tag", { title: role.name }, role.name);
  if (/^#[0-9a-f]{6}$/i.test(role.color)) tag.style.setProperty("--channel-role-color", role.color);
  return tag;
}

function channelRoleTags(ch) {
  const roles = (S.roles || []).filter((role) => ch?.access?.roles?.includes(role.id) && S.labelRoleIds?.has(role.id));
  return roles.length ? h("span.channel-role-tags", null, roles.map(roleTag)) : null;
}

function voiceInviteCard(id) {
  const room = channelById(id);
  return h("div.voice-invite-card", null,
    h("span.voice-invite-icon", { html: icon("speaker", 22), "aria-hidden": "true" }),
    h("div.voice-invite-info", null,
      h("strong", null, "Приглашение в голос"),
      h("span.muted", null, room?.name || "Канал недоступен")
    ),
    room ? h("button.btn.btn-primary.btn-sm", { type: "button", onclick: () => joinVoice(id) }, "Подключиться") : null
  );
}

function attachmentURL(a, download = false) {
  if (!/^\/uploads\/[a-f0-9]{24}(?:\.[a-z0-9]{1,8})?$/.test(a.url)) return a.url;
  const params = new URLSearchParams();
  if (S.mediaToken) params.set("media", S.mediaToken);
  if (download) {
    params.set("download", "1");
    params.set("name", a.name);
  }
  return params.size ? `${a.url}?${params}` : a.url;
}

function attachmentVideo(a) {
  const duration = h("span.file-preview-duration", { hidden: true });
  const video = h("video.file-preview-video", { src: attachmentURL(a), preload: "metadata", playsinline: true, "aria-hidden": "true" });
  video.muted = true;
  video.onloadedmetadata = () => {
    if (!Number.isFinite(video.duration)) return;
    const seconds = Math.floor(video.duration);
    duration.textContent = `${Math.floor(seconds / 60)}:${String(seconds % 60).padStart(2, "0")}`;
    duration.hidden = false;
    if (!video.controls) video.currentTime = Math.min(video.duration / 2, 0.15);
  };
  const cover = h("button.file-preview-cover", {
    type: "button", "aria-label": `Воспроизвести ${a.name}`,
    onclick: () => {
      video.controls = true;
      video.muted = false;
      video.removeAttribute("aria-hidden");
      if (video.readyState) video.currentTime = 0;
      cover.replaceWith(video);
      video.play().catch(() => {});
    },
  }, video, h("span.file-preview-play", { html: icon("play", 48), "aria-hidden": "true" }), duration);
  return h("div.file-preview", null, cover,
    h("div.file-preview-meta", null,
      h("span", null, a.name),
      h("a.icon-btn", { href: attachmentURL(a, true), html: icon("download", 20), title: "Скачать", "aria-label": `Скачать ${a.name}` })
    )
  );
}

async function previewTextFile(a) {
  const limit = 16 * 1024;
  const content = h("pre.attachment-text-preview", { role: "status", tabindex: 0 }, "Загрузка…");
  modal({ title: a.name, body: [content, h("a.btn", { href: attachmentURL(a, true) }, "Скачать файл")], okText: "Закрыть", cancelText: null });
  try {
    const response = await fetch(attachmentURL(a), { headers: { Range: `bytes=0-${limit - 1}` } });
    const length = response.headers.get("Content-Length");
    if (!response.ok || !response.headers.get("Content-Type")?.startsWith("text/plain") ||
        (!length && response.status !== 206) || Number(length) > limit) {
      await response.body?.cancel();
      throw new Error();
    }
    content.textContent = (await response.text()) + (a.size > limit ? "\n…" : "");
  } catch {
    content.textContent = "Предпросмотр недоступен.";
  }
}

function attachmentsEl(list) {
  const box = h("div.attachments");
  for (const a of list) {
    const url = attachmentURL(a);
    const mime = a.mime || "";
    // ширину берём такую, чтобы при max-height 340px картинка не сплющилась (вертикальные скрины с телефона)
    const ratio = a.width && a.height ? { aspectRatio: `${a.width} / ${a.height}`, width: Math.round(Math.min(420, a.width, (340 * a.width) / a.height)) + "px" } : {};
    if (mime.startsWith("image/")) {
      const img = h("img.att-image", { src: url, alt: a.name, loading: "lazy", style: ratio });
      img.onclick = () => openLightbox({ ...a, url }, img);
      img.onload = onChatImageLoad;
      box.append(img);
    } else if (mime.startsWith("video/")) {
      box.append(attachmentVideo(a));
    } else if (mime.startsWith("audio/")) {
      box.append(h("div.att-file", null, h("span", { html: icon("file", 28) }), h("div", { style: { flex: 1, minWidth: 0 } }, h("div.att-name", null, a.name), h("audio.att-audio", { src: url, controls: true, preload: "none" }))));
    } else {
      box.append(
        h(
          "div.att-file",
          null,
          h("span", { html: icon("file", 28) }),
          h("div", { style: { flex: 1, minWidth: 0 } }, h("a.att-name", { href: attachmentURL(a, true), style: { display: "block" } }, a.name), h("div.att-size", null, fmtSize(a.size || 0))),
          mime.startsWith("text/plain") ? h("button.btn.btn-sm", { type: "button", onclick: () => previewTextFile(a) }, "Открыть") : null,
          h("a.icon-btn", { href: attachmentURL(a, true), html: icon("download", 20), title: "Скачать", "aria-label": `Скачать ${a.name}` })
        )
      );
    }
  }
  return box;
}

function renderMessages({ keepOffset = false, toBottom = false } = {}) {
  if (S.view !== "text") return;
  const scroller = $("#messages");
  const inner = $("#messagesInner");
  const ch = channelById(S.textId);
  if (!isTextLike(ch)) {
    inner.replaceChildren();
    $("#jumpLatest").hidden = true;
    return;
  }
  const st = chStore(S.textId);
  const offsetFromBottom = scroller.scrollHeight - scroller.scrollTop;
  const wasBottom = isAtBottom();

  inner.innerHTML = "";
  if (!st.loaded) {
    inner.append(h("div.load-more", null, "Загрузка…"));
  } else if (st.hasMore) {
    inner.append(h("div.load-more", null, st.loading ? "Загрузка…" : ""));
  } else if (ch) {
    inner.append(
      h(
        "div.chat-welcome",
        null,
        ch.kind === "dm" ? avatar(ch.name, 80) : h("div.welcome-icon", { html: icon("hash", 40) }),
        h("h1", null, ch.kind === "dm" ? ch.name : "Добро пожаловать в #" + ch.name + "!"),
        h("p", null, ch.kind === "dm" ? "Начало личной переписки. Её видите только вы двое." : "Это начало канала #" + ch.name + ".")
      )
    );
  }
  let prev = null;
  for (const m of st.list) {
    if (!prev || !sameDay(prev.createdAt, m.createdAt)) {
      inner.append(h("div.day-divider", null, h("span", null, fmtDay(m.createdAt))));
      prev = null;
    }
    inner.append(messageEl(m, prev));
    prev = m;
  }
  if (keepOffset) scroller.scrollTop = scroller.scrollHeight - offsetFromBottom;
  else if (toBottom || wasBottom) scrollToBottom();
  renderTyping();
  updateJumpLatest();
}

function onChatImageLoad(e) {
  if (!e.target.isConnected || S.view !== "text") return;
  if (!S.unread.has(S.textId) && isAtBottom(200)) scrollToBottom();
  updateJumpLatest();
}

function updateJumpLatest() {
  const btn = $("#jumpLatest");
  btn.hidden = !S.textId || isAtBottom();
  if (btn.hidden) return;
  const count = S.unread.get(S.textId)?.count || 0;
  const label = count ? count + " " + plural(count, "новое сообщение", "новых сообщения", "новых сообщений") : "Вниз";
  const el = $("#latestLabel");
  if (el.textContent !== label) el.textContent = label;
}

function isAtBottom(slack = 40) {
  const s = $("#messages");
  return s.scrollHeight - s.scrollTop - s.clientHeight < slack;
}

function scrollToBottom() {
  const s = $("#messages");
  s.scrollTop = s.scrollHeight;
}

// jumpToMessage — открыть канал и долистать до сообщения (подгружая историю страницами)
async function jumpToMessage(channelId, id) {
  if (S.view !== "text" || S.textId !== channelId) {
    const st = chStore(channelId);
    const wait = st.loaded ? null : waitHistory(channelId);
    selectText(channelId);
    if (wait) await wait;
  }
  const st = chStore(channelId);
  for (let i = 0; i < 60 && !st.list.some((x) => x.id === id) && st.hasMore; i++) {
    const oldest = st.list.find((x) => !x.pending);
    if (!oldest) break;
    const wait = waitHistory(channelId);
    st.loading = false;
    requestHistory(channelId, oldest.id);
    if (!(await wait)) break;
  }
  if (S.textId !== channelId) return;
  requestAnimationFrame(() => jumpTo(id));
}

function jumpTo(id) {
  const el = $(`.msg[data-id="${id}"]`);
  if (!el) {
    if (S.textId) jumpToMessage(S.textId, id);
    return;
  }
  el.scrollIntoView({ block: "center", behavior: "smooth" });
  el.classList.remove("flash");
  void el.offsetWidth;
  el.classList.add("flash");
}

function renderTyping() {
  const box = $("#typing");
  const m = S.typing.get(S.textId);
  const names = m ? [...m.keys()].filter((n) => n !== S.me.nickname) : [];
  const keepBottom = Boolean(names.length) !== Boolean(box.childElementCount) && isAtBottom(2);
  if (!names.length) {
    box.replaceChildren();
  } else {
    const text =
      names.length === 1
        ? [h("b", null, names[0]), " печатает…"]
        : names.length <= 3
          ? [h("b", null, names.slice(0, -1).join(", ")), " и ", h("b", null, names[names.length - 1]), " печатают…"]
          : ["Несколько человек печатают…"];
    box.replaceChildren(h("span.typing-dots", null, h("i"), h("i"), h("i")), h("span", null, ...text));
  }
  if (keepBottom) scrollToBottom();
}

// ---------- редактирование ----------

function editorEl(m) {
  const ta = h("textarea", { rows: 1 });
  ta.value = m.text;
  const save = () => {
    const text = ta.value.trim();
    if (!text && !(m.attachments || []).length) {
      confirmDelete(m);
      return;
    }
    if (text !== m.text) send("edit", { id: m.id, text });
    stopEdit();
  };
  ta.addEventListener("keydown", (e) => {
    if (e.key === "Enter" && !e.shiftKey) {
      e.preventDefault();
      save();
    } else if (e.key === "Escape") {
      e.preventDefault();
      stopEdit();
    }
  });
  ta.addEventListener("input", () => autosize(ta));
  setTimeout(() => {
    ta.focus();
    ta.setSelectionRange(ta.value.length, ta.value.length);
    autosize(ta);
  });
  return h(
    "div.msg-editor",
    null,
    ta,
    h("div.hint", null, "Escape — ", h("a", { onclick: stopEdit }, "отмена"), " • Enter — ", h("a", { onclick: save }, "сохранить"))
  );
}

function startEdit(id) {
  S.editingId = id;
  renderMessages({});
  const el = $(`.msg[data-id="${id}"]`);
  if (el) el.scrollIntoView({ block: "nearest" });
}

function stopEdit() {
  S.editingId = 0;
  renderMessages({});
  $("#composerInput").focus();
}

function confirmDelete(m, skip) {
  if (skip) {
    send("delete", { id: m.id });
    return;
  }
  modal({
    title: "Удалить сообщение",
    body: [h("p", null, "Вы точно хотите удалить это сообщение?"), h("p.muted.small", null, "Подсказка: удерживайте Shift, чтобы удалять без подтверждения.")],
    okText: "Удалить",
    danger: true,
    onOk: () => send("delete", { id: m.id }),
  });
}

// ============================================================ композер

function releaseFile(p) {
  p.removed = true;
  if (p.xhr && !p.result) p.xhr.abort();
  if (p.preview) URL.revokeObjectURL(p.preview);
}

function pruneDrafts() {
  for (const [id, draft] of S.drafts) {
    if (isTextLike(channelById(id))) continue;
    draft.pending.forEach(releaseFile);
    S.drafts.delete(id);
  }
}

function resetComposer() {
  for (const draft of S.drafts.values()) draft.pending.forEach(releaseFile);
  S.drafts.clear();
  S.pending.forEach(releaseFile);
  S.pending = [];
  $("#composerInput").value = "";
  closeMentionPopup();
  setReply(null);
  renderPending();
}

function switchComposer(id) {
  const ta = $("#composerInput");
  closeMentionPopup();
  if (!isTextLike(channelById(S.textId))) {
    S.pending.forEach(releaseFile);
  } else if (ta.value || S.replyTo || S.pending.length) {
    S.drafts.set(S.textId, {
      text: ta.value, start: ta.selectionStart, end: ta.selectionEnd,
      replyTo: S.replyTo, pending: S.pending,
    });
  }
  const draft = S.drafts.get(id);
  S.drafts.delete(id);
  S.lastTypingSent = 0;
  S.pending = draft?.pending || [];
  ta.value = draft?.text || "";
  if (draft) ta.setSelectionRange(draft.start, draft.end);
  setReply(draft?.replyTo || null, false);
}

function renderComposerState() {
  const ch = channelById(S.textId);
  const ta = $("#composerInput");
  ta.placeholder = ch ? (ch.kind === "dm" ? `Написать @${ch.name}` : `Написать в #${ch.name}`) : "Выберите чат";
  ta.setAttribute("aria-label", ta.placeholder);
  ta.disabled = $("#attachBtn").disabled = $("#emojiBtn").disabled = !ch;
  updateSendButton();
}

function updateSendButton() {
  const btn = $("#sendBtn");
  const error = S.pending.some(p => p.error);
  const loading = S.pending.some(p => !p.result);
  btn.disabled = !S.textId || loading || (!S.pending.length && !$("#composerInput").value.trim());
  btn.title = error ? "Повторите загрузку или уберите файл" : loading ? "Файлы загружаются…" : "Отправить сообщение";
  btn.setAttribute("aria-label", btn.title);
}

function setReply(m, focus = true) {
  S.replyTo = m;
  const bar = $("#replyBar");
  const keepBottom = isAtBottom(2);
  bar.hidden = !m;
  bar.innerHTML = "";
  if (m) {
    const preview = m.text?.trim().replace(/\|\|[\s\S]+?\|\|/g, "Спойлер") || m.attachments?.[0]?.name || m.poll?.question || "Вложение";
    bar.append(
      h("span", { html: icon("reply", 18) }),
      h("div.reply-summary", null, h("b", null, "Ответ ", m.author), h("span", null, preview)),
      h("button.icon-btn", {
        html: icon("close", 18), title: "Отменить ответ", "aria-label": "Отменить ответ",
        onclick: () => { setReply(null); $("#composerInput").focus(); },
      })
    );
    if (focus) $("#composerInput").focus();
  }
  if (keepBottom) scrollToBottom();
}

function autosize(ta) {
  ta.style.height = "auto";
  ta.style.height = Math.min(ta.scrollHeight, window.innerHeight * 0.5) + "px";
}

function submitComposer() {
  if (!S.textId || S.view !== "text") return;
  const ta = $("#composerInput");
  const text = ta.value.replace(/\s+$/, "");
  if (S.pending.some((p) => p.error)) {
    toast("Повторите загрузку или уберите файл с ошибкой.", "error");
    return;
  }
  if (!text.trim() && !S.pending.length) return;
  if (S.pending.some((p) => !p.result)) {
    toast("Дождитесь загрузки файлов…");
    return;
  }
  const attachments = S.pending.map((p) => ({ ...p.result, width: p.width || 0, height: p.height || 0 }));
  const nonce = randomId(8);
  const channelId = S.textId;
  if (!send("send", { channelId, text, replyTo: S.replyTo ? S.replyTo.id : 0, attachments, nonce })) {
    toast("Нет связи с сервером.", "error");
    return;
  }
  const st = chStore(channelId);
  st.list.push({
    id: "p" + nonce,
    nonce,
    pending: true,
    channelId,
    author: S.me.nickname,
    text,
    createdAt: Date.now(),
    replyTo: S.replyTo ? { id: S.replyTo.id, author: S.replyTo.author, text: S.replyTo.text } : null,
    attachments,
    reactions: {},
  });
  ta.value = "";
  autosize(ta);
  setReply(null);
  S.pending.forEach(releaseFile);
  S.pending = [];
  renderPending();
  renderMessages({ toBottom: true });
  closeMentionPopup();
}

function addFiles(files) {
  if (!S.textId || S.view !== "text") return;
  for (const file of files) {
    if (!can("unlimited_upload") && file.size > S.maxUploadBytes) {
      toast(`«${file.name}» больше ${fmtSize(S.maxUploadBytes)}.`, "error");
      continue;
    }
    if (S.pending.length >= 10) {
      toast("Не больше 10 файлов за раз.", "error");
      break;
    }
    const p = { id: randomId(6), channelId: S.textId, file, name: file.name || "file" };
    if (file.type.startsWith("image/")) p.preview = URL.createObjectURL(file);
    S.pending.push(p);
    uploadPending(p);
  }
  renderPending();
  $("#composerInput").focus();
}

async function uploadPending(p) {
  p.error = null;
  p.progress = 0;
  try {
    if (p.preview && !p.width) {
      const dims = await imageSize(p.preview);
      if (p.removed) return;
      p.width = dims.w;
      p.height = dims.h;
    }
    p.result = await upload(p.file, f => {
      p.progress = Math.round(f * 100);
      const status = $(`.pending-file[data-id="${p.id}"] .file-status`);
      if (status) status.textContent = uploadStatus(p);
    }, p, p.channelId);
  } catch (e) {
    if (p.removed) return;
    p.error = e.message;
    if (S.pending.includes(p)) toast(`Не удалось загрузить «${p.name}»: ${e.message}`, "error");
  }
  if (S.pending.includes(p)) renderPending();
}

function uploadStatus(p) {
  if (p.result) return fmtSize(p.file.size);
  return p.progress < 100 ? `Загрузка · ${p.progress}%` : "Обработка…";
}

function imageSize(url) {
  return new Promise((res) => {
    const img = new Image();
    img.onload = () => res({ w: img.naturalWidth, h: img.naturalHeight });
    img.onerror = () => res({ w: 0, h: 0 });
    img.src = url;
  });
}

function upload(file, onProgress, holder, channelId = S.textId) {
  return new Promise((resolve, reject) => {
    const xhr = new XMLHttpRequest();
    holder.xhr = xhr;
    xhr.open("POST", "/api/upload");
    xhr.setRequestHeader("X-Session", S.me.id);
    xhr.setRequestHeader("X-Media-Token", S.mediaToken);
    if (channelId) xhr.setRequestHeader("X-Channel", String(channelId));
    xhr.upload.onprogress = (e) => e.lengthComputable && onProgress(e.loaded / e.total);
    xhr.onload = () => {
      if (xhr.status === 200) {
        try {
          resolve(JSON.parse(xhr.responseText));
        } catch {
          reject(new Error("плохой ответ сервера"));
        }
      } else reject(new Error(xhr.status === 413 ? "файл слишком большой" : "ошибка " + xhr.status));
    };
    xhr.onerror = () => reject(new Error("сеть"));
    xhr.onabort = () => reject(new Error("отменено"));
    const fd = new FormData();
    fd.append("file", file, file.name || "paste.png");
    xhr.send(fd);
  });
}

function renderPending() {
  const keepBottom = isAtBottom(2);
  updateSendButton();
  const box = $("#pendingFiles");
  box.hidden = !S.pending.length;
  box.innerHTML = "";
  for (const p of S.pending) {
    box.append(
      h(
        "div.pending-file",
        { dataset: { id: p.id } },
        h("div.thumb", null, p.preview ? h("img", { src: p.preview, alt: "" }) : h("span", { html: icon("file", 22) })),
        h("div.file-info", null,
          h("div.name", { title: p.name }, p.name),
          p.error ? h("button.retry", {
            title: p.error, "aria-label": "Повторить загрузку " + p.name,
            onclick: () => { uploadPending(p); renderPending(); },
          }, "Ошибка · Повторить") : h("span.file-status", null, uploadStatus(p))
        ),
        h("button.icon-btn.remove", {
          html: icon("close", 18),
          title: "Убрать", "aria-label": "Убрать " + p.name,
          onclick: () => {
            releaseFile(p);
            S.pending = S.pending.filter((x) => x !== p);
            renderPending();
          },
        })
      )
    );
  }
  if (keepBottom) scrollToBottom();
}

// ---------- упоминания ----------

let mentionState = null;

function updateMentionPopup() {
  const ta = $("#composerInput");
  const before = ta.value.slice(0, ta.selectionStart);
  const m = before.match(/(?:^|\s)@([^\s@]{0,32})$/);
  if (!m) return closeMentionPopup();
  const q = m[1].toLowerCase();
  const list = knownNicks()
    .filter((n) => n.toLowerCase().startsWith(q) && n !== S.me.nickname)
    .slice(0, 8);
  if ("everyone".startsWith(q)) list.push("everyone");
  if (!list.length) return closeMentionPopup();
  mentionState = { list, sel: 0, start: before.length - m[1].length - 1 };
  drawMentionPopup();
}

function drawMentionPopup() {
  let pop = $("#mentionPopup");
  if (!pop) {
    pop = h("div.mention-popup#mentionPopup");
    $(".composer-wrap").style.position = "relative";
    $(".composer-wrap").append(pop);
  }
  pop.innerHTML = "";
  pop.append(h("div.label", { style: { padding: "0 8px 6px" } }, "Участники"));
  mentionState.list.forEach((n, i) => {
    pop.append(
      h(
        "div.item" + (i === mentionState.sel ? ".sel" : ""),
        { onmousedown: (e) => (e.preventDefault(), applyMention(n)) },
        avatar(n, 24),
        h("span", null, n)
      )
    );
  });
}

function applyMention(nick) {
  const ta = $("#composerInput");
  const end = ta.selectionStart;
  ta.value = ta.value.slice(0, mentionState.start) + "@" + nick + " " + ta.value.slice(end);
  updateSendButton();
  const pos = mentionState.start + nick.length + 2;
  ta.setSelectionRange(pos, pos);
  closeMentionPopup();
  ta.focus();
}

function closeMentionPopup() {
  mentionState = null;
  const pop = $("#mentionPopup");
  if (pop) pop.remove();
}

function bindComposer() {
  const ta = $("#composerInput");
  ta.addEventListener("keydown", (e) => {
    if (mentionState) {
      if (e.key === "ArrowDown" || e.key === "ArrowUp") {
        e.preventDefault();
        const n = mentionState.list.length;
        mentionState.sel = (mentionState.sel + (e.key === "ArrowDown" ? 1 : n - 1)) % n;
        drawMentionPopup();
        return;
      }
      if (e.key === "Enter" || e.key === "Tab") {
        e.preventDefault();
        applyMention(mentionState.list[mentionState.sel]);
        return;
      }
      if (e.key === "Escape") {
        closeMentionPopup();
        return;
      }
    }
    if (e.key === "Enter" && !e.shiftKey && !e.isComposing) {
      e.preventDefault();
      submitComposer();
    } else if (e.key === "Escape" && S.replyTo) {
      setReply(null);
    } else if (e.key === "ArrowUp" && !ta.value) {
      const st = chStore(S.textId);
      const last = [...st.list].reverse().find((m) => m.author === S.me.nickname && !m.pending);
      if (last) {
        e.preventDefault();
        startEdit(last.id);
      }
    }
  });
  ta.addEventListener("input", () => {
    const keepBottom = isAtBottom(2);
    updateSendButton();
    autosize(ta);
    if (keepBottom) scrollToBottom();
    updateMentionPopup();
    const now = Date.now();
    if (ta.value && now - S.lastTypingSent > 3000) {
      S.lastTypingSent = now;
      send("typing", { channelId: S.textId });
    }
  });
  ta.addEventListener("blur", () => setTimeout(closeMentionPopup, 100));
  ta.addEventListener("paste", (e) => {
    const files = [...(e.clipboardData?.files || [])];
    if (files.length) {
      e.preventDefault();
      addFiles(files);
    }
  });
  $("#attachBtn").onclick = (e) => {
    const btn = e.currentTarget;
    if (layerAnchor === btn && $("#layer").children.length) return closeLayer();
    const menu = h(
      "div.ctx-menu",
      null,
      menuItem("Загрузить файл", () => (closeLayer(), $("#fileInput").click()), { iconName: "file" }),
      menuItem("Создать опрос", () => (closeLayer(), pollDialog()), { iconName: "poll" })
    );
    popover(menu, btn, { side: "top" });
  };
  $("#fileInput").onchange = (e) => {
    addFiles([...e.target.files]);
    e.target.value = "";
  };
  $("#emojiBtn").onclick = (e) =>
    emojiPicker(e.currentTarget, (emoji) => {
      const pos = ta.selectionStart ?? ta.value.length;
      ta.value = ta.value.slice(0, pos) + emoji + ta.value.slice(pos);
      updateSendButton();
      ta.focus();
      ta.setSelectionRange(pos + emoji.length, pos + emoji.length);
    });

  // drag & drop
  const chat = $("#chatView");
  let depth = 0;
  chat.addEventListener("dragenter", (e) => {
    if (![...e.dataTransfer.types].includes("Files")) return;
    depth++;
    $("#dropOverlay").hidden = false;
  });
  chat.addEventListener("dragleave", () => {
    depth = Math.max(0, depth - 1);
    if (!depth) $("#dropOverlay").hidden = true;
  });
  chat.addEventListener("dragover", (e) => e.preventDefault());
  chat.addEventListener("drop", (e) => {
    e.preventDefault();
    depth = 0;
    $("#dropOverlay").hidden = true;
    const files = [...(e.dataTransfer?.files || [])];
    if (files.length) addFiles(files);
  });

  $("#jumpLatest").onclick = () => {
    scrollToBottom();
    markRead(S.textId);
    updateJumpLatest();
    if (!mobileLayout.matches) ta.focus();
  };
  // подгрузка истории
  $("#messages").addEventListener("scroll", () => {
    if (!S.textId || S.view !== "text") return;
    updateJumpLatest();
    const s = $("#messages");
    const st = chStore(S.textId);
    if (s.scrollTop < 300 && st.loaded && st.hasMore && !st.loading && st.list.length) {
      const first = st.list.find((m) => typeof m.id === "number");
      if (first) requestHistory(S.textId, first.id);
    }
    if (S.unread.has(S.textId) && isAtBottom() && !document.hidden) markRead(S.textId);
  });
  new ResizeObserver(updateJumpLatest).observe($("#messages"));
}

// ============================================================ сцена голосового канала

const videoEls = new Map();

function videoFor(key, stream, mirror = false) {
  let v = videoEls.get(key);
  if (!v) {
    v = h("video", { autoplay: true, playsinline: true });
    v.muted = true;
    videoEls.set(key, v);
  }
  if (v.srcObject !== stream) v.srcObject = stream;
  v.style.transform = mirror ? "scaleX(-1)" : "";
  return v;
}

function streamSoundButton(user, isMe) {
  const remote = voice.remote.get(user.id);
  const track = isMe ? voice.screenAudioTrack() : remote?.screenAudio?.track;
  if (!track) return null;
  const muted = isMe ? !track.enabled : !!remote.screenMuted;
  const title = isMe
    ? (muted ? "Передавать звук экрана" : "Отключить звук экрана для всех")
    : (muted ? "Включить звук трансляции" : "Выключить звук трансляции");
  return h("button.icon-btn", {
    title, "aria-label": title, "aria-pressed": String(!muted),
    html: icon(muted ? "headphonesOff" : "speaker", 18),
    onclick: e => {
      e.stopPropagation();
      if (isMe) track.enabled = muted;
      else {
        remote.screenMuted = !muted;
        voice.updateVolume(user.id);
      }
      renderStage();
    },
  });
}

function renderStage() {
  if (S.view !== "voice") return;
  const chId = S.stageVoiceId;
  const ch = channelById(chId);
  const grid = $("#stageGrid");
  const joined = voice.active && voice.channelId === chId;
  const members = voiceMembers(chId);
  renderHeader();

  const lock = $("#stLock");
  lock.disabled = !joined || !ch || Boolean(ch.voiceLockOwnerId && ch.voiceLockOwnerId !== S.me.id);
  lock.title = ch?.voiceLockOwnerId ? "Открыть вход" : "Закрыть вход";
  lock.setAttribute("aria-label", lock.title);
  lock.setAttribute("aria-pressed", String(Boolean(ch?.voiceLockOwnerId)));
  lock.onclick = () => send("voice-lock", { channelId: chId, value: !ch?.voiceLockOwnerId });
  $("#stageControls").hidden = !joined;
  $("#stageJoin").hidden = joined;
  if (!joined) {
    grid.innerHTML = "";
    $("#stageJoinTitle").textContent = ch ? ch.name : "";
    $("#stageJoinSub").textContent = members.length ? "Сейчас в канале:" : "В канале пока никого нет.";
    const old = $(".stage-join .avatars");
    if (old) old.remove();
    if (members.length) $("#stageJoinSub").after(h("div.avatars", null, members.map((u) => avatar(u.nickname, 48))));
    $("#stageJoinBtn").onclick = () => joinVoice(chId);
    return;
  }

  const tiles = [];
  for (const u of members) {
    const isMe = u.id === S.me.id;
    if (u.screen) {
      const watching = isMe || S.watching.has(u.id);
      const stream = isMe ? voice.screenStream : watching ? voice.remoteVideo(u.id) : null;
      const key = "screen:" + u.id;
      const tile = h("div.tile" + (S.focusTile === key ? ".focused" : ""), { dataset: { key }, onclick: () => watching && toggleFocus(key) });
      if (!watching) {
        // как в Discord: чужую трансляцию принимаем только по кнопке — не грузим процессор зря
        tile.append(
          h(
            "div.tile-watch",
            null,
            h("button.btn.btn-primary", {
              onclick: (e) => {
                e.stopPropagation();
                S.watching.add(u.id);
                renderStage();
                updateVideoSubscriptions();
              },
            }, "Смотреть трансляцию")
          )
        );
      } else if (stream) tile.append(videoFor(key, stream));
      else tile.append(h("div.muted", null, "Подключение к трансляции…"));
      tile.append(
        h("div.tile-label", null, h("span.live-badge", null, "В ЭФИРЕ"), h("span", null, isMe ? "Ваш экран" : u.nickname)),
        h(
          "div.tile-actions",
          null,
          watching ? streamSoundButton(u, isMe) : null,
          h("button.icon-btn", {
            html: icon("expand", 18),
            title: "Во весь экран",
            onclick: (e) => {
              e.stopPropagation();
              const v = tile.querySelector("video");
              (v || tile).requestFullscreen?.();
            },
          }),
          !isMe && watching
            ? h("button.icon-btn", {
                html: icon("close", 18),
                title: "Перестать смотреть",
                onclick: (e) => {
                  e.stopPropagation();
                  S.watching.delete(u.id);
                  if (S.focusTile === key) S.focusTile = "";
                  renderStage();
                  updateVideoSubscriptions();
                },
              })
            : null
        )
      );
      tiles.push(tile);
    }
    const key = "user:" + u.id;
    const tile = h("div.tile" + (S.focusTile === key ? ".focused" : ""), { dataset: { key, speak: u.id }, onclick: (e) => userMenu(e, u) });
    if (S.speaking.has(u.id)) tile.classList.add("speaking");
    tile.style.setProperty("--participant-color", avatarColor(u.nickname));
    const cam = u.camera ? (isMe ? voice.cameraStream : voice.remoteCamera(u.id)) : null;
    if (cam) tile.classList.add("has-video");
    tile.append(
      cam ? videoFor("camera:" + u.id, cam, isMe) : avatar(u.nickname, 80),
      h(
        "div.tile-label",
        null,
        u.deafened ? h("span", { html: icon("headphonesOff", 16) }) : u.muted || u.serverMuted ? h("span", { html: icon("micOff", 16) }) : null,
        u.serverHum ? h("span", { html: icon("speaker", 16), title: "Включено мычание" }) : null,
        S.localMutes[u.nickname.toLowerCase()] && !isMe ? h("span", { title: "Заглушён вами" }, "🔇") : null,
        h("span", null, u.nickname + (isMe ? " (вы)" : "")),
        qualityEl(u.id),
        !isMe && (S.volumes[u.nickname.toLowerCase()] ?? 100) !== 100 ? h("span", { style: { opacity: 0.7, fontSize: "12px" } }, (S.volumes[u.nickname.toLowerCase()] ?? 100) + "%") : null
      )
    );
    tiles.push(tile);
  }
  if (S.focusTile && !tiles.some((t) => t.dataset.key === S.focusTile)) S.focusTile = "";

  grid.innerHTML = "";
  grid.classList.toggle("focus", !!S.focusTile);
  if (S.focusTile) {
    const focused = tiles.find((t) => t.dataset.key === S.focusTile);
    grid.append(focused);
    const strip = h("div.stage-strip", null, tiles.filter((t) => t !== focused));
    grid.append(strip);
    for (const t of strip.children) t.classList.add("focused");
  } else {
    grid.append(...tiles);
  }
  layoutStage();
  for (const v of grid.querySelectorAll("video")) v.play().catch(() => {});
  for (const [key, v] of videoEls) if (!v.isConnected) {
    v.srcObject = null;
    videoEls.delete(key);
  }
}

const TILE_GAP = 8;
const TILE_RATIO = 16 / 9;

/**
 * Как в Discord: плитки 16:9, число колонок подбирается так, чтобы плитки были максимально
 * крупными и все влезали в окно. Неполный последний ряд центрируется (flex-wrap).
 */
function layoutStage() {
  const grid = $("#stageGrid");
  if (!grid || grid.offsetParent === null) return;
  const cs = getComputedStyle(grid);
  const W = grid.clientWidth - parseFloat(cs.paddingLeft) - parseFloat(cs.paddingRight);
  let H = grid.clientHeight - parseFloat(cs.paddingTop) - parseFloat(cs.paddingBottom);
  let n = grid.querySelectorAll(":scope > .tile").length;
  if (grid.classList.contains("focus")) {
    const strip = grid.querySelector(".stage-strip");
    if (strip && strip.children.length) H -= strip.offsetHeight + TILE_GAP;
    n = 1;
  }
  if (!n || W <= 0 || H <= 0) return;
  let best = 0;
  for (let cols = 1; cols <= n; cols++) {
    const rows = Math.ceil(n / cols);
    // Учитываем и вертикальную раскладку, когда по ширине тесно.
    const w = Math.min((W - TILE_GAP * (cols - 1)) / cols, ((H - TILE_GAP * (rows - 1)) / rows) * TILE_RATIO);
    if (w > best) best = w;
  }
  const w = Math.max(120, Math.floor(best) - 1);
  grid.style.setProperty("--tile-w", w + "px");
  grid.style.setProperty("--tile-h", Math.floor(w / TILE_RATIO) + "px");
  // аватар в маленьких плитках тоже уменьшаем
  grid.style.setProperty("--tile-av", Math.min(1.4, Math.max(0.5, w / 360)).toFixed(2));
}

function toggleFocus(key) {
  S.focusTile = S.focusTile === key ? "" : key;
  renderStage();
}

// ============================================================ всплывающие меню

// кнопка, открывшая текущий поповер: клик по ней не должен тут же его закрывать
let layerAnchor = null;

function closeLayer() {
  const layer = $("#layer");
  if (layer.classList.contains("above-settings") && layer.contains(document.activeElement)) layerAnchor?.focus();
  layerAnchor = null;
  layer.replaceChildren();
  layer.classList.remove("above-settings");
  $$(".msg.menu-open").forEach((el) => el.classList.remove("menu-open"));
}

function popover(content, anchor, { side = "right", x, y } = {}) {
  closeLayer();
  const pop = h("div.popover", null, content);
  const layer = $("#layer");
  const inSettings = !!anchor?.closest(".settings");
  layer.classList.toggle("above-settings", inSettings);
  layer.append(pop);
  layerAnchor = anchor || null;
  const r = anchor ? anchor.getBoundingClientRect() : { left: x, right: x, top: y, bottom: y };
  const pw = pop.offsetWidth;
  const ph = pop.offsetHeight;
  let left = side === "right" ? r.right + 8 : side === "left" ? r.left - pw - 8 : r.left;
  let top = side === "top" ? r.top - ph - 8 : side === "bottom" ? r.bottom + 8 : r.top;
  if (x != null) {
    left = x;
    top = y;
  }
  left = Math.max(8, Math.min(left, innerWidth - pw - 8));
  top = Math.max(8, Math.min(top, innerHeight - ph - 8));
  pop.style.left = left + "px";
  pop.style.top = top + "px";
  if (inSettings) $("button", pop)?.focus({ preventScroll: true });
  return pop;
}

function menuItem(label, onclick, { danger = false, check = null, iconName = null } = {}) {
  return h(
    "button.menu-item" + (danger ? ".danger" : ""),
    {
      onclick: (e) => {
        e.stopPropagation();
        if (check == null) closeLayer();
        onclick(e);
      },
    },
    h("span", null, label),
    check != null ? h("span.menu-check" + (check ? ".on" : "")) : iconName ? h("span", { html: icon(iconName, 18) }) : null
  );
}

// ---------- быстрое меню звука: ПКМ по себе внизу слева (и по кнопкам микрофона/звука)

async function audioMenu(e, focus = "") {
  e.preventDefault();
  e.stopPropagation();
  const s = S.settings;
  let devs = [];
  try {
    devs = await navigator.mediaDevices.enumerateDevices();
  } catch {}
  const list = (kind, fallback) => [
    ["", "По умолчанию"],
    ...devs.filter((d) => d.kind === kind && d.deviceId && d.deviceId !== "default" && d.deviceId !== "communications").map((d, i) => [d.deviceId, d.label || `${fallback} ${i + 1}`]),
  ];
  const ins = list("audioinput", "Микрофон");
  const outs = list("audiooutput", "Динамики");
  const canSink = "setSinkId" in HTMLMediaElement.prototype;
  const open = { in: focus === "in", out: focus === "out" };
  const menu = h("div.ctx-menu.audio-menu");

  const slider = (title, value, onInput, onChange) => {
    const label = h("label", null, `${title}: ${value}%`);
    const r = h("input", { type: "range", min: 0, max: 200, step: 5, value });
    r.oninput = () => {
      label.textContent = `${title}: ${r.value}%`;
      onInput(+r.value);
    };
    r.onchange = () => onChange(+r.value);
    return h("div.slider-row", null, label, r);
  };
  const devicePicker = (key, title, options, current, onPick) => {
    const name = (options.find(([v]) => v === current) || options[0])[1];
    const head = h(
      "button.menu-item.audio-dev-head" + (open[key] ? ".open" : ""),
      {
        onclick: (ev) => {
          ev.stopPropagation();
          open[key] = !open[key];
          draw();
        },
      },
      h("span.audio-dev-text", null, h("span.audio-dev-title", null, title), h("span.audio-dev-name", null, name)),
      h("span", { html: icon("chevronRight", 16) })
    );
    const out = [head];
    if (open[key]) {
      out.push(
        h(
          "div.audio-dev-list",
          null,
          options.map(([v, label]) =>
            h(
              "button.menu-item.audio-dev" + (v === current ? ".on" : ""),
              {
                onclick: (ev) => {
                  ev.stopPropagation();
                  open[key] = false;
                  onPick(v);
                  draw();
                },
              },
              h("span", null, label),
              h("span.audio-radio" + (v === current ? ".on" : ""))
            )
          )
        )
      );
    }
    return out;
  };

  const draw = () => {
    menu.innerHTML = "";
    menu.append(
      ...devicePicker("in", "Устройство ввода", ins, s.inputDevice, (v) => {
        s.inputDevice = v;
        saveSettings();
        voice.restartMic();
      }),
      slider(
        "Громкость микрофона",
        s.inputVolume,
        (v) => voice.mic && voice.mic.chain && voice.setInputVolume(v),
        (v) => {
          voice.setInputVolume(v);
          saveSettings();
        }
      ),
      h("div.menu-sep"),
      ...(canSink
        ? devicePicker("out", "Устройство вывода", outs, s.outputDevice, (v) => {
            s.outputDevice = v;
            saveSettings();
            voice.setOutputDevice(v);
          })
        : []),
      slider(
        "Громкость звука",
        s.outputVolume,
        (v) => {
          s.outputVolume = v;
          voice.settings = s;
          voice.applyAllVolumes();
        },
        () => saveSettings()
      ),
      h("div.menu-sep"),
      menuItem(S.muted || S.deafened ? "Включить микрофон" : "Выключить микрофон", toggleMute, { iconName: S.muted || S.deafened ? "mic" : "micOff" }),
      menuItem(S.deafened ? "Включить звук" : "Выключить звук", toggleDeafen, { iconName: S.deafened ? "headphones" : "headphonesOff" }),
      menuItem("Настройки голоса", () => openSettings("voice"), { iconName: "gear" })
    );
  };
  draw();
  const anchor = $(".user-panel");
  const pop = popover(menu, anchor, { side: "top" });
  pop.classList.add("audio-pop");
  // при раскрытии списка меню растёт вверх — держим его над панелью
  new ResizeObserver(() => {
    if (!pop.isConnected) return;
    const r = anchor.getBoundingClientRect();
    pop.style.top = Math.max(8, r.top - pop.offsetHeight - 8) + "px";
  }).observe(pop);
}

function userMenuByNick(e, nick) {
  const u = onlineMembers().find((x) => x.nickname === nick);
  userMenu(e, u || { id: "", nickname: nick, offline: true });
}

function openMemberRole(nickname) {
  openSettings("adm-people");
  const search = $(".member-search", settingsEl);
  search.value = nickname;
  search.oninput();
  const row = $$(".member-actions", settingsEl).find(el => el.dataset.nick === nickname.toLowerCase());
  if (!row) return;
  row.addEventListener("toggle", () => {
    $("select", row)?.focus({ preventScroll: true });
    row.scrollIntoView({ block: "nearest" });
  }, { once: true });
  row.open = true;
}

function userMenu(e, u) {
  e.preventDefault();
  e.stopPropagation();
  const isMe = S.me && u.id === S.me.id;
  const key = u.nickname.toLowerCase();
  const card = h("div.profile-card");
  card.append(
    profileBanner(u.nickname, "banner-top"),
    avatar(u.nickname, 80),
    h(
      "div.body",
      null,
      h("h3", null, u.nickname),
      h(
        "div.sub",
        null,
        u.offline ? offlineText(u.nickname) : u.voiceChannelId ? "🔊 " + ((channelById(u.voiceChannelId) || {}).name || "") : "В сети",
        u.admin ? " · администратор" : ""
      )
    )
  );
  const menu = h("div.ctx-menu");
  const inMyVoice = !isMe && !u.offline && u.voiceChannelId && u.voiceChannelId === myVoiceChannel();
  if (inMyVoice) {
    const val = S.volumes[key] ?? 100;
    const label = h("label", null, `Громкость: ${val}%`);
    const slider = h("input", { type: "range", min: 0, max: 200, step: 5, value: val });
    slider.oninput = () => {
      label.textContent = `Громкость: ${slider.value}%`;
      voice.setVolume(key, u.id, +slider.value);
    };
    slider.onchange = () => {
      S.volumes[key] = +slider.value;
      lsSet("z228.volumes", S.volumes);
      renderStage();
    };
    menu.append(h("div.slider-row", null, label, slider));
    if (val !== 100) {
      menu.append(
        menuItem("Сбросить громкость", () => {
          delete S.volumes[key];
          lsSet("z228.volumes", S.volumes);
          voice.setVolume(key, u.id, 100);
          renderStage();
        })
      );
    }
    const muted = !!S.localMutes[key];
    menu.append(
      menuItem(
        "Заглушить",
        () => {
          S.localMutes[key] = !S.localMutes[key];
          lsSet("z228.localMutes", S.localMutes);
          voice.setLocalMute(key, u.id, S.localMutes[key]);
          closeLayer();
          renderChannels();
          renderStage();
        },
        { check: muted }
      )
    );
  }
  if (!isMe && u.nickname !== S.bot) {
    menu.append(menuItem("Написать сообщение", () => (closeLayer(), send("dm-open", { name: u.nickname })), { iconName: "reply" }));
    if (myVoiceChannel() && !inMyVoice) {
      menu.append(menuItem("Пригласить в голосовой канал", () => (closeLayer(), send("voice-invite", { name: u.nickname })), { iconName: "speaker" }));
    }
  }
  if (!isMe) {
    menu.append(
      menuItem("Упомянуть", () => {
        const ta = $("#composerInput");
        if (S.view !== "text") selectText(S.textId);
        ta.value += (ta.value && !ta.value.endsWith(" ") ? " " : "") + "@" + u.nickname + " ";
        updateSendButton();
        ta.focus();
      })
    );
  }
  if (isMe) {
    menu.append(menuItem("Сменить аватарку", () => openSettings("profile"), { iconName: "edit" }));
    menu.append(menuItem("Настройки", () => openSettings(), { iconName: "gear" }));
  }
  const manage = !isMe && u.nickname !== S.bot && (can("mute") && !u.offline || can("kick") && S.members.some((m) => m.nickname.toLowerCase() === key));
  if (manage) {
    menu.append(h("div.menu-sep"));
    if (can("admin") && S.roles.length && S.members.some(m => m.nickname.toLowerCase() === key)) {
      const current = S.roles.find(role => role.id === S.userRoles[key]);
      const label = current
        ? h("span.profile-role", null, h("span.role-dot", { style: { backgroundColor: current.color } }),
          h("span", null, current.name))
        : "Назначить роль";
      const item = menuItem(label, () => openMemberRole(u.nickname), { iconName: "edit" });
      item.classList.add("role-shortcut");
      item.title = current ? "Изменить роль · " + current.name : "Назначить роль";
      item.setAttribute("aria-label", item.title);
      menu.append(item);
    }
    if (can("mute") && !u.offline) {
      menu.append(menuItem("Заглушить для всех", () => (send("server-mute", { sessionId: u.id, value: !u.serverMuted }), closeLayer()), { check: !!u.serverMuted }));
      if (u.voiceChannelId || u.serverHum) {
        menu.append(menuItem(u.serverHum ? "Снять мычание" : "Заменить голос мычанием",
          () => (send("server-hum", { sessionId: u.id, value: !u.serverHum }), closeLayer()), { iconName: "speaker" }));
      }
      if (u.voiceChannelId) menu.append(menuItem("Отключить от голоса", () => send("disconnect-voice", { sessionId: u.id }), { danger: true }));
    }
    if (can("kick")) menu.append(menuItem("Забанить " + u.nickname, () => banDialog(u), { danger: true }));
    if (can("kick") && !u.offline) menu.append(
      menuItem(
        "Выгнать " + u.nickname,
        () =>
          modal({
            title: "Выгнать " + u.nickname,
            body: h("p", null, "Пользователь будет отключён от сервера (сможет зайти снова)."),
            okText: "Выгнать",
            danger: true,
            onOk: () => send("kick", { sessionId: u.id }),
          }),
        { danger: true }
      )
    );
  }
  if (menu.children.length) card.append(h("div", { style: { padding: "0 8px 8px" } }, menu));
  const anchor = e.currentTarget instanceof Element ? e.currentTarget : null;
  popover(card, anchor, { side: anchor && anchor.closest(".members") ? "left" : "right" });
}

// бан: по сессии, если человек в сети, иначе по нику
function banDialog(u) {
  closeLayer();
  modal({
    title: "Забанить " + u.nickname,
    body: [
      h("p", null, "Участник потеряет доступ к серверу. Аккаунт и роль сохранятся. Снять бан можно в разделе «Участники и баны»."),
      h("p.muted.small", null, "Приглашение будет отозвано. Остальные, кто уже вошёл по нему, сохранят доступ."),
    ],
    okText: "Забанить",
    danger: true,
    onOk: () => send("ban", u.offline || !u.id ? { name: u.nickname } : { sessionId: u.id }),
  });
}

function offlineText(nick) {
  const m = (S.members || []).find((x) => x.nickname.toLowerCase() === nick.toLowerCase());
  return m ? "Не в сети · был(а) " + agoText(m.lastSeen) : "Не в сети";
}

function channelMenu(e, ch, anchor = null) {
  if (ch.temporaryOwnerId) {
    if (ch.temporaryOwnerId !== S.me.id) return;
    e.preventDefault();
    popover(h("div.ctx-menu", null, menuItem("Лимит участников", () => roomDialog(ch))), anchor,
      anchor ? { side: "bottom" } : { x: e.clientX, y: e.clientY });
    return;
  }
  if (!can("channels") || ch.kind === "dm") return;
  e.preventDefault();
  const menu = h(
    "div.ctx-menu",
    null,
    ch.kind === "voice" ? menuItem("Лимит участников", () => roomDialog(ch)) : null,
    menuItem("Переименовать", () => renameChannelDialog(ch), { iconName: "edit" }),
    menuItem("Доступ к каналу", () => channelAccessDialog(ch), { iconName: "lock" }),
    can("admin") ? menuItem("Переместить в папку", () => moveChannelToFolder(ch), { iconName: "folder" }) : null,
    menuItem("Выше", () => send("channel-move", { id: ch.id, dir: -1 }), { iconName: "up" }),
    menuItem("Ниже", () => send("channel-move", { id: ch.id, dir: 1 }), { iconName: "down" }),
    h("div.menu-sep"),
    menuItem("Удалить канал", () => deleteChannelDialog(ch), { danger: true, iconName: "trash" })
  );
  popover(menu, anchor, anchor ? { side: "bottom" } : { x: e.clientX, y: e.clientY });
}

function messageMenu(e, m, anchor = null) {
  e.preventDefault();
  const mine = m.author === S.me.nickname;
  const el = e.currentTarget.closest(".msg");
  el.classList.add("menu-open");
  const quick = h(
    "div",
    { style: { display: "flex", gap: "2px", padding: "4px 4px 6px" } },
    QUICK_REACTIONS.slice(0, 6).map((emoji) =>
      h("button.icon-btn", { style: { fontSize: "20px", width: "34px", height: "34px" }, onclick: () => (send("react", { id: m.id, emoji }), closeLayer()) }, emoji)
    )
  );
  const menu = h("div.ctx-menu", null, quick);
  menu.append(menuItem("Ответить", () => setReply(m), { iconName: "reply" }));
  if (m.text) menu.append(menuItem("Копировать текст", () => navigator.clipboard?.writeText(m.text), { iconName: "file" }));
  if (mine && !m.poll && !m.voiceInvite) menu.append(menuItem("Изменить", () => startEdit(m.id), { iconName: "edit" }));
  menu.append(menuItem(m.pinned ? "Открепить" : "Закрепить", () => send("pin", { id: m.id, value: !m.pinned }), { iconName: "pin" }));
  if (mine || (can("messages") && !isDm(m.channelId))) menu.append(h("div.menu-sep"), menuItem("Удалить сообщение", () => confirmDelete(m, e.shiftKey), { danger: true, iconName: "trash" }));
  popover(menu, anchor, anchor ? { side: "top" } : { x: e.clientX, y: e.clientY });
}

function emojiPicker(anchor, onPick, msgEl) {
  // повторный клик по той же кнопке — закрыть
  if (anchor && layerAnchor === anchor && $("#layer").children.length) return closeLayer();
  if (msgEl) msgEl.classList.add("menu-open");
  const grid = h("div.emoji-grid");
  const search = h("input.input.search", { placeholder: "Найти эмодзи" });
  const draw = (q) => {
    grid.innerHTML = "";
    for (const g of EMOJI_GROUPS) {
      const items = q ? g.items.filter(([, words]) => words.includes(q)) : g.items;
      if (!items.length) continue;
      grid.append(h("div.emoji-cat", null, g.name));
      for (const [e, words] of items) {
        grid.append(
          h(
            "button",
            {
              title: words.split(" ")[0],
              onclick: () => {
                onPick(e);
                closeLayer();
              },
            },
            e
          )
        );
      }
    }
  };
  search.oninput = () => draw(search.value.trim().toLowerCase());
  draw("");
  const pop = popover(h("div.emoji-picker", null, search, grid), anchor, { side: "top" });
  pop.addEventListener("click", (e) => e.stopPropagation());
  setTimeout(() => search.focus());
}

// ---------- просмотр картинок: стрелки листают картинки канала, колесо/клик — зум, перетаскивание — сдвиг

let lightboxClose = null;

function closeLightbox() {
  if (lightboxClose) lightboxClose();
  else $("#lightbox").hidden = true;
}

function openLightbox(a, fromImg) {
  closeLightbox();
  const lb = $("#lightbox");
  // все картинки в загруженной истории текущего канала, по порядку
  const imgs = [...$$("#messagesInner img.att-image")];
  const gallery = imgs.map((el) => ({ url: el.getAttribute("src"), name: el.alt || "" }));
  let idx = fromImg ? imgs.indexOf(fromImg) : -1;
  if (idx < 0) idx = gallery.findIndex((g) => g.url === a.url);
  if (idx < 0) {
    gallery.splice(0, gallery.length, { url: a.url, name: a.name || "" });
    idx = 0;
  }

  const img = h("img", { draggable: "false" });
  const stageEl = h("div.lb-stage", null, img);
  const counter = h("span.lb-count");
  const zoomLabel = h("button.lb-btn.lb-zoom", { title: "Сбросить масштаб (0)" });
  const orig = h("a.lb-btn", { target: "_blank", rel: "noopener", title: "Открыть оригинал", html: icon("download", 20) });
  const prev = h("button.lb-nav.lb-prev", { title: "Предыдущая (←)", html: icon("chevronLeft", 28) });
  const next = h("button.lb-nav.lb-next", { title: "Следующая (→)", html: icon("chevronRight", 28) });
  const bar = h(
    "div.lb-bar",
    null,
    counter,
    h("button.lb-btn", { title: "Уменьшить (−)", text: "−", onclick: () => zoomBy(1 / 1.4) }),
    zoomLabel,
    h("button.lb-btn", { title: "Увеличить (+)", text: "+", onclick: () => zoomBy(1.4) }),
    orig,
    h("button.lb-btn", { title: "Закрыть (Esc)", html: icon("close", 20), onclick: () => closeLightbox() })
  );
  lb.innerHTML = "";
  lb.append(stageEl, prev, next, bar);
  lb.hidden = false;

  let scale = 1;
  let tx = 0;
  let ty = 0;
  const MIN = 1;
  const MAX = 8;
  const apply = () => {
    img.style.transition = "";
    img.style.transform = `translate(${tx}px, ${ty}px) scale(${scale})`;
    img.style.cursor = scale > 1 ? "grab" : "zoom-in";
    zoomLabel.textContent = Math.round(scale * 100) + "%";
  };
  // не даём утащить картинку за край
  const clamp = () => {
    const mx = Math.max(0, (img.offsetWidth * scale - stageEl.clientWidth) / 2);
    const my = Math.max(0, (img.offsetHeight * scale - stageEl.clientHeight) / 2);
    tx = Math.max(-mx, Math.min(mx, tx));
    ty = Math.max(-my, Math.min(my, ty));
  };
  // зум с сохранением точки под курсором (cx, cy — относительно центра сцены)
  const zoomTo = (ns, cx = 0, cy = 0) => {
    ns = Math.max(MIN, Math.min(MAX, ns));
    const k = ns / scale;
    tx = cx - (cx - tx) * k;
    ty = cy - (cy - ty) * k;
    scale = ns;
    if (scale === 1) tx = ty = 0;
    clamp();
    apply();
  };
  const zoomBy = (f) => zoomTo(scale * f);
  const fromCenter = (e) => {
    const r = stageEl.getBoundingClientRect();
    return [e.clientX - (r.left + r.width / 2), e.clientY - (r.top + r.height / 2)];
  };

  const show = (i) => {
    idx = (i + gallery.length) % gallery.length;
    const g = gallery[idx];
    scale = 1;
    tx = ty = 0;
    img.src = g.url;
    img.alt = g.name;
    orig.href = g.url;
    counter.textContent = gallery.length > 1 ? `${idx + 1} / ${gallery.length}` : "";
    prev.hidden = next.hidden = gallery.length < 2;
    apply();
  };

  stageEl.addEventListener(
    "wheel",
    (e) => {
      e.preventDefault();
      zoomTo(scale * Math.exp(-e.deltaY * 0.0015), ...fromCenter(e));
    },
    { passive: false }
  );

  // клик по картинке — зум ×2.5 в точку / сброс; перетаскивание при увеличении — сдвиг
  let drag = null;
  img.addEventListener("pointerdown", (e) => {
    if (e.button !== 0) return;
    e.preventDefault();
    drag = { x: e.clientX, y: e.clientY, tx, ty, moved: false };
    img.setPointerCapture(e.pointerId);
  });
  img.addEventListener("pointermove", (e) => {
    if (!drag) return;
    const dx = e.clientX - drag.x;
    const dy = e.clientY - drag.y;
    if (Math.abs(dx) + Math.abs(dy) > 4) drag.moved = true;
    if (scale > 1 && drag.moved) {
      tx = drag.tx + dx;
      ty = drag.ty + dy;
      clamp();
      img.style.cursor = "grabbing";
      img.style.transition = "none";
      img.style.transform = `translate(${tx}px, ${ty}px) scale(${scale})`;
    }
  });
  img.addEventListener("pointerup", (e) => {
    if (!drag) return;
    const d = drag;
    drag = null;
    if (d.moved) {
      // свайп по неувеличенной картинке листает
      const dx = e.clientX - d.x;
      if (scale === 1 && gallery.length > 1 && Math.abs(dx) > 60) show(idx + (dx < 0 ? 1 : -1));
      else apply();
      return;
    }
    if (scale > 1) zoomTo(1);
    else zoomTo(2.5, ...fromCenter(e));
  });
  img.addEventListener("pointercancel", () => (drag = null));

  prev.onclick = () => show(idx - 1);
  next.onclick = () => show(idx + 1);
  zoomLabel.onclick = () => zoomTo(1);
  // клик по пустому месту вокруг картинки закрывает
  lb.onclick = (e) => {
    if (e.target === lb || e.target === stageEl) closeLightbox();
  };

  const onKey = (e) => {
    let handled = true;
    if (e.key === "ArrowLeft") show(idx - 1);
    else if (e.key === "ArrowRight") show(idx + 1);
    else if (e.key === "+" || e.key === "=") zoomBy(1.4);
    else if (e.key === "-" || e.key === "_") zoomBy(1 / 1.4);
    else if (e.key === "0") zoomTo(1);
    else if (e.key === "Escape") closeLightbox();
    else handled = false;
    if (handled) {
      e.preventDefault();
      e.stopPropagation();
    }
  };
  window.addEventListener("keydown", onKey, true);
  lightboxClose = () => {
    window.removeEventListener("keydown", onKey, true);
    lightboxClose = null;
    lb.hidden = true;
    lb.innerHTML = "";
  };
  show(idx);
}

// ============================================================ модалки

function modal({ title, body, okText = "Готово", cancelText = "Отмена", danger = false, onOk, init, onClose }) {
  const back = h("div.modal-backdrop");
  const close = () => { back.remove(); onClose?.(); };
  const ok = h("button.btn" + (danger ? ".btn-danger" : ".btn-primary"), {
    onclick: () => {
      if (onOk && onOk(back, close) === false) return;
      close();
    },
  }, okText);
  const box = h(
    "div.modal",
    { onclick: (e) => e.stopPropagation() },
    h("div.modal-head", null, h("h2", null, title)),
    h("div.modal-body", null, body),
    h("div.modal-foot", null, cancelText ? h("button.btn.btn-link", { onclick: close }, cancelText) : null, ok)
  );
  back.append(box);
  back.onclick = close;
  back.addEventListener("keydown", (e) => {
    if (e.key === "Escape") close();
    if (e.key === "Enter" && e.target.tagName === "INPUT") ok.click();
  });
  document.body.append(back);
  if (init) init(box);
  const inp = box.querySelector("input");
  (inp || ok).focus();
  return back;
}

function roomDialog(ch = null) {
  const name = h("input.input", { maxlength: 50, placeholder: "Комната " + S.nick });
  const limit = h("input.input", { type: "number", min: "0", step: "1", value: String(ch?.voiceLimit || 0) });
  modal({ title: ch ? ch.name : "Временная комната", okText: ch ? "Сохранить" : "Создать и войти",
    body: [ch ? null : h("label.field", null, h("span", null, "Название"), name),
      h("label.field", null, h("span", null, "Лимит участников (0 — без лимита)"), limit)].filter(Boolean),
    onOk: () => {
      if (!limit.reportValidity()) return false;
      const voiceLimit = Number(limit.value);
      if (ch) send("voice-set-limit", { channelId: ch.id, voiceLimit });
      else joinVoice(0, false, { name: name.value.trim(), voiceLimit });
    } });
}

function createChannelDialog(kind, folder = null) {
  let k = kind;
  const name = h("input", { maxlength: 50 });
  const rowT = h("button.radio-row.channel-kind", { type: "button", onclick: () => pick("text") }, h("span", { html: icon("hash", 22) }), h("span", null, h("b", null, "Текстовый"), h("span.muted.small", null, "Сообщения и файлы")));
  const rowV = h("button.radio-row.channel-kind", { type: "button", onclick: () => pick("voice") }, h("span", { html: icon("speaker", 22) }), h("span", null, h("b", null, "Голосовой"), h("span.muted.small", null, "Голос и демонстрация экрана")));
  const pick = (x) => {
    k = x;
    name.placeholder = k === "text" ? "новый-канал" : "Новый канал";
    rowT.classList.toggle("sel", x === "text");
    rowV.classList.toggle("sel", x === "voice");
    rowT.setAttribute("aria-pressed", String(x === "text"));
    rowV.setAttribute("aria-pressed", String(x === "voice"));
  };
  pick(k);
  modal({
    title: folder ? `Создать канал в «${folder.name}»` : "Создать канал",
    body: [h("div.label", { style: { marginBottom: "8px" } }, "Тип канала"), rowT, rowV, h("label.field", { style: { marginTop: "16px" } }, h("span", null, "Название"), name)],
    okText: "Создать",
    onOk: () => {
      if (!name.value.trim()) return false;
      send("channel-create", { kind: k, name: name.value, folderId: folder?.id });
    },
  });
}

function folderNameDialog(folder) {
  const name = h("input", { maxlength: 50, value: folder?.name || "" });
  modal({ title: folder ? "Переименовать папку" : "Создать папку",
    body: h("label.field", null, h("span", null, "Название папки"), name),
    okText: folder ? "Сохранить" : "Создать",
    onOk: () => name.value.trim() ? send(folder ? "folder-rename" : "folder-create", { id: folder?.id, name: name.value }) : false,
  });
}

function folderMenu(folder, anchor) {
  const empty = !S.channels.some((ch) => ch.folderId === folder.id);
  popover(h("div.ctx-menu", null,
    menuItem("Доступ к папке", () => channelAccessDialog(folder), { iconName: "lock" }),
    menuItem("Переименовать", () => folderNameDialog(folder), { iconName: "edit" }),
    empty ? menuItem("Удалить пустую папку", () => modal({
      title: `Удалить папку «${folder.name}»?`, body: h("p", null, "Папка пуста."),
      okText: "Удалить", danger: true, onOk: () => send("folder-delete", { id: folder.id }),
    }), { iconName: "trash", danger: true }) : null,
  ), anchor, { side: "bottom" });
}

function moveChannelToFolder(ch) {
  const folders = [["0", "Вне папок"], ...(S.folders || []).map(({ id, name }) => [String(id), name])];
  const picker = select(folders, String(ch.folderId || 0), () => {});
  modal({
    title: `Переместить «${ch.name}»`,
    body: [h("label.field", null, h("span", null, "Папка"), picker), h("p.muted.small", null, "Доступ к папке применяется ко всем её каналам. Дополнительные ограничения канала сохраняются.")],
    okText: "Переместить",
    onOk: () => send("channel-folder", { id: ch.id, folderId: Number(picker.value) }),
  });
}

function channelAccessDialog(ch) {
  const folder = ch.kind === "folder";
  const restricted = h("input", { type: "checkbox", checked: !!ch.access });
  const selectedRoles = ch.access?.roles || [];
  const selectedMembers = ch.access?.members || [];
  const labels = new Map((S.members || []).map(({ nickname }) => [nickname.toLowerCase(), nickname]));
  labels.set(S.me.nickname.toLowerCase(), S.me.nickname);

  const choices = (title, items, selected) => {
    const fields = items.map(([value, name]) => {
      const input = h("input", { type: "checkbox", checked: selected.includes(value), value });
      return h("label.channel-access-check", null, input, name);
    });
    return h("fieldset.channel-access-options", null, h("legend", null, title),
      fields.length ? h("div.channel-access-list", null, fields) : h("p.muted.small", null, "Список пока пуст."));
  };
  const roles = choices(folder ? "Роли и метки" : "Роли", (S.roles || []).map((role) => [role.id, folder ? roleTag(role) : role.name]), selectedRoles);
  const members = choices("Участники", Array.from(labels).sort((a, b) => a[1].localeCompare(b[1], "ru")), selectedMembers);
  members.classList.add("access-members");
  const options = h("div.channel-access-grid", { hidden: !restricted.checked }, roles, members);
  restricted.onchange = () => { options.hidden = !restricted.checked; };
  modal({
    title: `Доступ к ${folder ? "папке" : "каналу"} «${ch.name}»`,
    body: [h("label.channel-access-check.channel-access-switch", null, restricted, h("strong", null, "Ограничить доступ")),
      h("p.muted.small", null, folder ? "Выбранные роли получают доступ к папке и становятся её метками. Дополнительные ограничения отдельных каналов продолжают действовать." : "Администраторы, выбранные участники и пользователи выбранных ролей могут открыть канал, если у них есть доступ к его папке."), options],
    okText: "Сохранить",
    onOk: () => send(folder ? "folder-access" : "channel-access", {
      id: ch.id, value: restricted.checked,
      roleIds: $$("input:checked", roles).map((el) => Number(el.value)),
      keys: $$("input:checked", members).map((el) => el.value),
    }),
  });
}

function renameChannelDialog(ch) {
  const name = h("input", { value: ch.name, maxlength: 50 });
  modal({
    title: "Переименовать канал",
    body: h("label.field", null, h("span", null, "Название"), name),
    okText: "Сохранить",
    onOk: () => {
      if (!name.value.trim()) return false;
      send("channel-rename", { id: ch.id, name: name.value });
    },
  });
}

function deleteChannelDialog(ch) {
  modal({
    title: "Удалить канал",
    body: h("p", null, `Удалить ${ch.kind === "text" ? "#" : "🔊 "}${ch.name}? `, ch.kind === "text" ? "Все сообщения канала будут удалены." : ""),
    okText: "Удалить канал",
    danger: true,
    onOk: () => send("channel-delete", { id: ch.id }),
  });
}

// ============================================================ настройки

let settingsSection = "voice";
let settingsEl = null;
let settingsIndex = false;
let settingsOpener = null;
let lastPersonalSection = "voice";
let lastServerSection = "";
let stopMicTest = null;
let stopPreview = null; // «Послушать себя» с фильтром голоса

function openSettings(section) {
  closeLayer();
  settingsIndex = mobileLayout.matches && (!section || section === "server");
  settingsSection = section === "server" ? lastServerSection || firstAdminTab() : section || lastPersonalSection;
  if (!settingsEl) {
    settingsOpener = document.activeElement;
    $("#app").inert = true;
    settingsEl = h("div.settings", { role: "dialog", "aria-label": "Настройки", "aria-modal": "true" });
    document.body.append(settingsEl);
  }
  renderSettings();
  const target = mobileLayout.matches && !settingsIndex ? ".settings-back" : ".settings-nav [aria-current=page]";
  $(target, settingsEl)?.focus();
}

function closeSettings() {
  if (settingsEl?.contains(layerAnchor)) closeLayer();
  inviteView = null;
  S.invitesRequested = false;
  S.bansRequested = false;
  S.aiRequested = false;
  S.aiMemoryRequested = false;
  S.desktopInviteRequested = false;
  if (stopMicTest) stopMicTest.stop();
  stopMicTest = null;
  if (stopPreview) stopPreview.stop();
  stopPreview = null;
  S.onVoiceStats = null;
  if (settingsEl) settingsEl.remove();
  settingsEl = null;
  $("#app").inert = false;
  settingsOpener?.focus({ preventScroll: true });
  settingsOpener = null;
}

function toggleRow(title, desc, value, onChange) {
  const sw = h("button.switch" + (value ? ".on" : ""), {
    type: "button", role: "switch", "aria-label": title, "aria-checked": String(!!value),
    dataset: { settingsControl: title },
  });
  sw.onclick = () => {
    const v = !sw.classList.contains("on");
    sw.classList.toggle("on", v);
    sw.setAttribute("aria-checked", String(v));
    onChange(v);
  };
  return h("label.toggle-row", null, h("span", null, h("span.t", null, title), desc ? h("span.d", null, desc) : null), sw);
}

function select(options, value, onChange) {
  const sel = h("select.input");
  for (const [v, label] of options) sel.append(h("option", { value: v, selected: v === value }, label));
  if (onChange) sel.onchange = () => onChange(sel.value);
  return sel;
}

// Ответы сервера (ключи, роли, баны) перерисовывают раздел целиком. Чтобы не терять то, что человек
// печатает в этот момент, запоминаем текст полей и фокус и восстанавливаем после перерисовки.
function settingsDrafts() {
  if (!settingsEl) return null;
  const fields = [...settingsEl.querySelectorAll("input, textarea")].filter((x) => !x.readOnly && x.placeholder && !["range", "checkbox", "color"].includes(x.type));
  const values = new Map(fields.filter((x) => x.value).map((x) => [x.placeholder, x.value]));
  const ae = document.activeElement;
  const focus = fields.includes(ae) ? { ph: ae.placeholder, start: ae.selectionStart, end: ae.selectionEnd } : null;
  return { values, focus };
}

function restoreDrafts(d) {
  if (!d || !settingsEl) return;
  for (const x of settingsEl.querySelectorAll("input, textarea")) {
    if (!x.value && d.values.has(x.placeholder)) x.value = d.values.get(x.placeholder);
  }
  if (d.focus) {
    const x = [...settingsEl.querySelectorAll("input, textarea")].find((y) => y.placeholder === d.focus.ph);
    if (x) {
      x.focus();
      try {
        x.setSelectionRange(d.focus.start, d.focus.end);
      } catch {}
    }
  }
}

function confirmSettingsExit(admin = false) {
  const title = admin ? "Выйти из админки?" : "Выйти из аккаунта?";
  const hasDrafts = S.drafts.size || $("#composerInput").value.trim() || S.pending.length || S.replyTo;
  const description = admin
    ? "Вы останетесь в чате. Для повторного входа в админку понадобится пароль администратора."
    : "Вы вернётесь на экран входа и отключитесь от голосового канала." +
      (hasDrafts ? " Черновики в каналах и личных сообщениях не сохранятся." : "");
  const action = admin ? "Выйти из админки" : "Выйти";
  const dialog = h("dialog.modal.settings-confirm", {
    "aria-labelledby": "settings-confirm-title",
    "aria-describedby": "settings-confirm-description",
  }, h("form", { method: "dialog" },
    h("div.modal-head", null, h("h2#settings-confirm-title", null, title)),
    h("div.modal-body", null, h("p#settings-confirm-description", null, description)),
    h("div.modal-foot", null,
      h("button.btn", { type: "submit", value: "cancel", autofocus: true }, "Отмена"),
      h("button.btn.btn-danger", { type: "submit", value: "confirm" }, action),
    ),
  ));
  dialog.addEventListener("close", () => {
    dialog.remove();
    if (dialog.returnValue === "confirm") {
      if (admin) send("admin-logout");
      else logout();
    }
  }, { once: true });
  document.body.append(dialog);
  dialog.showModal();
}

// A nonempty title links directly to the matching section heading.
const settingsSearchTerms = {
  profile: [["", "аватар фото ник фон цвет обложка баннер gif"], ["Смена пароля", "пароль безопасность"]],
  voice: [
    ["", "голос устройство ввода вывод наушники динамики громкость"],
    ["Проверка микрофона", "микрофон тест"],
    ["Режим ввода", "рация push-to-talk ptt"],
    ["Обработка звука", "шумодав шумоподавление rnnoise"],
    ["Дополнительные настройки микрофона", "гейт порог эхо усиление"],
    ["Фильтр голоса", "эффекты изменить голос"],
  ],
  video: [["", "видео"], ["Демонстрация экрана", "стрим трансляция качество"]],
  look: [["Тема", "светлая тёмная"], ["Дизайн", "острова классический"], ["Палитра", "цвета"]],
  notify: [["", "звуки сообщения оповещения"]],
  keys: [["", "сочетания разметка"], ...(isDesktop ? [["Глобальные клавиши", "рация ptt"]] : [])],
  app: [["Версия", "обновление"], ["Сервер", "сменить сервер"], ["", "ярлык рабочий стол"]],
  admin: [["", "пароль администратора"]],
  "adm-access": [["", "приглашение ссылка инвайт ключи доступа"]],
  "adm-people": [["", "бан блокировка онлайн назначить роль удалить участника"]],
  "adm-accounts": [["", "аккаунты пароль участника"]],
  "adm-channels": [["", "папки"]],
  "adm-ai": [["", "бот deepseek память картинки"]],
  "adm-backup": [["", "бэкап скачать"]],
};

const settingsServerIcons = {
  admin: "lock",
  "adm-access": "lock",
  "adm-people": "users",
  "adm-roles": "crown",
  "adm-accounts": "lock",
  "adm-stats": "chart",
  "adm-labels": "eye",
  "adm-channels": "hash",
  "adm-ai": "sparkle",
  "adm-backup": "download",
};

function renderSettings() {
  if (!settingsEl) return;
  if (settingsEl.contains(layerAnchor)) closeLayer();
  if (settingsSection !== "adm-access") inviteView = null;
  const sameSection = settingsEl.dataset.section === settingsSection;
  const directory = sameSection && $(".member-directory", settingsEl);
  const expanded = sameSection && $("details.settings-extra[open]", settingsEl);
  const drafts = sameSection ? settingsDrafts() : null;
  const scrollTop = sameSection ? $(".settings-content-scroll", settingsEl)?.scrollTop : 0;
  const previousSearch = $(".settings-nav input[type=search]", settingsEl);
  const searching = previousSearch && document.activeElement === previousSearch;
  if (stopMicTest) {
    stopMicTest.stop();
    stopMicTest = null;
  }
  if (stopPreview) {
    stopPreview.stop();
    stopPreview = null;
  }
  const tabs = adminTabs();
  if (isAdminSection() && !tabs.some(([id]) => id === settingsSection)) {
    settingsSection = tabs[0]?.[0] || "admin";
  }
  const onServer = isAdminSection();
  settingsEl.dataset.section = settingsSection;
  if (onServer) lastServerSection = settingsSection;
  else if (settingsSection !== "donate") lastPersonalSection = settingsSection;
  const previousFocus = document.activeElement?.dataset.settingsControl;
  const previousList = $(".settings-nav-list", settingsEl);
  const previousGroup = previousList?.dataset.group;
  const previousScroll = previousList?.scrollTop || 0;
  settingsEl.classList.toggle("settings-index", settingsIndex);
  S.onVoiceStats = null;
  settingsEl.replaceChildren();

  const appSections = [
    ["profile", "Профиль", "user"],
    ["voice", "Звук и микрофон", "headphones"],
    ["video", "Камера и экран", "camera"],
    ["look", "Внешний вид", "sliders"],
    ["notify", "Уведомления", "bell"],
    ["keys", "Горячие клавиши", "keyboard"],
    ...(isDesktop ? [["app", "Приложение для ПК", "screen"]] : []),
  ];
  const serverSections = tabs.length
    ? tabs.map(([id, label]) => [id, label, settingsServerIcons[id]])
    : [["admin", "Войти как админ", settingsServerIcons.admin]];
  const navBtn = (id, label, iconName, heading) => h("button.settings-nav-item" + (settingsSection === id ? ".sel" : ""), {
    type: "button",
    "aria-current": settingsSection === id ? "page" : null,
    dataset: { settingsControl: id },
    onclick: () => {
      search.value = "";
      settingsSection = id;
      settingsIndex = false;
      renderSettings();
      const destination = $$("h3, summary", settingsEl).find((el) => el.textContent === heading);
      if (destination?.matches("summary")) destination.parentElement.open = true;
      if (destination) destination.scrollIntoView({ block: "start" });
      else $(".settings-content-scroll", settingsEl).scrollTop = 0;
      if (mobileLayout.matches) $(".settings-back", settingsEl)?.focus();
      else $(".settings-nav [aria-current=page]", settingsEl)?.focus({ preventScroll: true });
    },
  }, h("span.settings-nav-icon", { html: icon(iconName, 18) }), h("span", null, label));
  const switchGroup = (server) => {
    if (server === onServer) return;
    settingsSection = server ? lastServerSection || serverSections[0][0] : lastPersonalSection;
    renderSettings();
  };
  const groupButton = (server, label) => h("button", {
    type: "button",
    "aria-pressed": String(server === onServer),
    dataset: { settingsControl: server ? "server-group" : "app-group" },
    onclick: () => switchGroup(server),
  }, label);
  const closeButton = () => h("button.icon-btn", {
    type: "button", title: "Закрыть настройки", "aria-label": "Закрыть настройки", html: icon("close", 20), onclick: closeSettings,
  });
  const groups = h("div.settings-groups", { role: "group", "aria-label": "Группы настроек" },
    groupButton(false, "Личные"), groupButton(true, "Сервер"));
  const list = h("div.settings-nav-list", { dataset: { group: onServer ? "server" : "app" } });
  const search = h("input.input", { type: "search", placeholder: "Поиск настроек", "aria-label": "Поиск настроек" });
  search.value = previousSearch?.value || "";
  const filterSections = () => {
    const query = search.value.trim().toLowerCase().replaceAll("ё", "е");
    groups.hidden = !!query;
    list.replaceChildren();
    const sections = query ? [...appSections, ...serverSections] : onServer ? serverSections : appSections;
    for (const [id, label, iconName] of sections) {
      if (!query || label.toLowerCase().includes(query)) {
        list.append(navBtn(id, label, iconName));
        continue;
      }
      for (const [title, keywords] of settingsSearchTerms[id] || []) {
        if ((title + " " + keywords).toLowerCase().replaceAll("ё", "е").includes(query)) {
          list.append(navBtn(id, title || label, iconName, title));
        }
      }
    }
    if (!list.childElementCount) list.append(h("p.muted.small", { role: "status" }, "Ничего не найдено"));
  };
  search.oninput = filterSections;
  search.onkeydown = (event) => {
    if (event.key === "Enter") $("button", list)?.click();
    if (event.key === "ArrowDown") $("button", list)?.focus();
  };
  filterSections();
  const nickname = S.me?.nickname || S.nick;
  const nav = h("nav.settings-nav", { "aria-label": "Разделы настроек" },
    h("div.settings-nav-header", null, h("h2", null, "Настройки"), h("div.settings-mobile-close", null, closeButton())),
    h("div.settings-account", null, avatar(nickname, 36),
      h("div.settings-account-text", null, h("strong", null, nickname), S.admin ? h("span", null, "Вход администратора") : null)),
    search, groups,
    list,
    h("div.settings-nav-footer", null,
      navBtn("donate", "Поддержать", "heart"),
      S.admin ? h("button.settings-nav-item", { type: "button", onclick: () => confirmSettingsExit(true) },
        h("span.settings-nav-icon", { html: icon("crown", 18) }), "Выйти из админки") : null,
      h("button.settings-nav-item.danger", { type: "button", onclick: () => confirmSettingsExit() },
        h("span.settings-nav-icon", { html: icon("logout", 18) }), "Выйти"),
    ),
  );
  const content = h("div.settings-content-inner");
  const back = h("button.settings-back.btn", {
    type: "button",
    onclick: () => {
      settingsIndex = true;
      renderSettings();
      $(".settings-nav [aria-current=page]", settingsEl)?.focus();
    },
  }, h("span", { html: icon("chevronLeft", 16) }), "К разделам");
  settingsEl.append(nav, h("div.settings-content", null,
    h("div.settings-toolbar", null, back, closeButton()),
    h("div.settings-content-scroll", null, content),
  ));

  const tab = tabs.find(([id]) => id === settingsSection);
  const fn = tab
    ? (c) => {
        c.append(h("h2", null, tab[1]));
        if (tab[2]) c.append(h("p.muted", { style: { marginTop: "-8px" } }, tab[2]));
        tab[3](c);
      }
    : { profile: settingsProfile, voice: settingsVoice, video: settingsVideo, look: settingsLook, notify: settingsNotify, keys: settingsKeys, app: settingsApp, admin: settingsAdmin, donate: settingsDonate }[settingsSection];
  fn(content);
  if (expanded && $("details.settings-extra", content)) $("details.settings-extra", content).open = true;
  restoreDrafts(drafts);
  $(".member-search", settingsEl)?.oninput();
  if (directory && settingsSection === "adm-people") {
    const next = $(".member-directory", settingsEl);
    const opened = new Set($$("details[open]", directory).map(row => row.dataset.nick));
    for (const row of $$("details", next)) row.open = opened.has(row.dataset.nick);
    next.scrollTop = directory.scrollTop;
  }
  if (scrollTop) $(".settings-content-scroll", settingsEl).scrollTop = scrollTop;
  if (searching) search.focus({ preventScroll: true });
  if (list.dataset.group === previousGroup) list.scrollTop = previousScroll;
  if (previousFocus) {
    $$("[data-settings-control]", settingsEl)
      .find((button) => button.dataset.settingsControl === previousFocus)?.focus({ preventScroll: true });
  }
}

function settingsVoice(c) {
  const s = S.settings;
  c.append(h("h2", null, "Звук и микрофон"));
  const inSel = h("div");
  const outSel = h("div");
  c.append(h("div.grid2", null,
    h("label.field", null, h("span", null, "Микрофон"), inSel),
    h("label.field", null, h("span", null, "Наушники или динамики"), outSel)
  ));

  const fillDevices = async () => {
    let devs = [];
    try {
      devs = await navigator.mediaDevices.enumerateDevices();
    } catch {}
    const ins = [["", "По умолчанию"], ...devs.filter((d) => d.kind === "audioinput" && d.deviceId && d.deviceId !== "default").map((d, i) => [d.deviceId, d.label || `Микрофон ${i + 1}`])];
    const outs = [["", "По умолчанию"], ...devs.filter((d) => d.kind === "audiooutput" && d.deviceId && d.deviceId !== "default").map((d, i) => [d.deviceId, d.label || `Динамики ${i + 1}`])];
    inSel.innerHTML = "";
    outSel.innerHTML = "";
    inSel.append(
      select(ins, s.inputDevice, (v) => {
        s.inputDevice = v;
        saveSettings();
        voice.restartMic();
      })
    );
    const outSelect = select(outs, s.outputDevice, (v) => {
      s.outputDevice = v;
      saveSettings();
      voice.setOutputDevice(v);
    });
    if (!("setSinkId" in HTMLMediaElement.prototype)) {
      outSelect.disabled = true;
      outSelect.title = "Браузер не поддерживает выбор устройства вывода";
    }
    outSel.append(outSelect);
  };
  fillDevices();

  const volLabel = h("span", null, `Громкость звука: ${s.outputVolume}%`);
  const vol = h("input", { type: "range", min: 0, max: 200, step: 5, value: s.outputVolume });
  vol.oninput = () => {
    s.outputVolume = +vol.value;
    volLabel.textContent = `Громкость звука: ${s.outputVolume}%`;
    voice.settings = s;
    voice.applyAllVolumes();
  };
  vol.onchange = saveSettings;
  const inVolLabel = h("span", null, `Громкость микрофона: ${s.inputVolume}%`);
  const inVol = h("input", { type: "range", min: 0, max: 200, step: 5, value: s.inputVolume });
  inVol.oninput = () => {
    inVolLabel.textContent = `Громкость микрофона: ${inVol.value}%`;
    if (voice.mic && voice.mic.chain) voice.setInputVolume(+inVol.value);
  };
  inVol.onchange = () => {
    voice.setInputVolume(+inVol.value);
    saveSettings();
  };
  c.append(h("div.grid2", null, h("label.field", null, inVolLabel, inVol), h("label.field", null, volLabel, vol)));

  c.append(h("h3", null, "Проверка микрофона"));
  // индикатор в дБ: шкала от -80 до 0, отметка — порог гейта
  const dbToPct = (db) => Math.max(0, Math.min(100, ((db + 80) / 80) * 100));
  const bar = h("div");
  const marker = h("div.meter-marker");
  const meter = h("div.meter.meter-db", null, bar, marker);
  const levelText = h("span.meter-text", null, "— дБ");
  const placeMarker = () => {
    marker.hidden = !s.gate;
    marker.style.left = dbToPct(s.gateDb) + "%";
  };
  placeMarker();
  const showLevel = ({ db, open }) => {
    bar.style.width = dbToPct(db) + "%";
    bar.classList.toggle("closed", !!s.gate && !open);
    levelText.textContent = (db < -99 ? "—" : Math.round(db)) + " дБ" + (s.gate ? (open ? " · гейт открыт" : " · гейт закрыт") : "");
  };
  const testBtn = h("button.btn.btn-primary", null, "Проверить");
  const startTest = async () => {
    const test = await micTest(voice.micConstraints(), showLevel, { rnnoise: s.rnnoise, gate: s.gate, thresholdDb: s.gateDb });
    if (!testBtn.isConnected) return test.stop();
    stopMicTest = test;
    testBtn.textContent = "Остановить";
    fillDevices(); // после разрешения появляются названия устройств
  };
  testBtn.onclick = async () => {
    if (stopMicTest) {
      stopMicTest.stop();
      stopMicTest = null;
      testBtn.textContent = "Проверить";
      bar.style.width = "0";
      levelText.textContent = "— дБ";
      return;
    }
    try {
      await startTest();
    } catch (e) {
      toast("Нет доступа к микрофону: " + e.message, "error");
    }
  };
  c.append(h("div", { style: { display: "flex", gap: "16px", alignItems: "center" } }, testBtn, meter, levelText));
  if (!window.isSecureContext) {
    c.append(h("p.info-box", { style: { marginTop: "16px", borderLeftColor: "var(--danger)" } }, "Страница открыта по HTTP не с localhost — браузер не даст доступ к микрофону. Откройте адрес с https://."));
  }

  c.append(h("h3", null, "Режим ввода"));
  if (isDesktop) {
    c.append(h("div.toggle-row", null,
      h("div.t", null, desktopPtt() ? "Рация · " + desktopInfo().bindings.ptt.name : "Микрофон включён постоянно"),
      h("button.btn", { onclick: () => {
        settingsSection = "keys";
        renderSettings();
      } }, "Настроить рацию")
    ));
  }
  if (!isDesktop) c.append(
    toggleRow("Режим рации", "Удерживайте клавишу, чтобы говорить в активном окне чата.", s.pushToTalk, (v) => {
      s.pushToTalk = v;
      saveSettings();
      voice.applyMicGate();
      renderSettings();
    })
  );
  if (s.pushToTalk && !isDesktop) {
    const kb = h("button.keybind", null, s.pttKey ? keyLabel(s.pttKey) : "Не назначена");
    kb.onclick = () => {
      kb.classList.add("recording");
      kb.textContent = "Нажмите клавишу…";
      const onKey = (e) => {
        e.preventDefault();
        e.stopPropagation();
        window.removeEventListener("keydown", onKey, true);
        kb.classList.remove("recording");
        if (e.code !== "Escape") s.pttKey = e.code;
        kb.textContent = s.pttKey ? keyLabel(s.pttKey) : "Не назначена";
        saveSettings();
      };
      window.addEventListener("keydown", onKey, true);
    };
    c.append(h("div.toggle-row", null, h("div.t", null, "Клавиша рации"), kb));
  }

  function gateControls() {
    const label = h("span", null, `Порог: ${s.gateDb} дБ`);
    const slider = h("input", { type: "range", min: -80, max: -10, step: 1, value: s.gateDb });
    const apply = (db) => {
      s.gateDb = db;
      label.textContent = `Порог: ${db} дБ`;
      slider.value = db;
      voice.setGateThreshold(db);
      if (stopMicTest) stopMicTest.setThreshold(db);
      placeMarker();
    };
    slider.oninput = () => apply(+slider.value);
    slider.onchange = saveSettings;
    const calBtn = h("button.btn", null, "Замерить шум");
    calBtn.onclick = async () => {
      calBtn.disabled = true;
      try {
        if (!stopMicTest) await startTest();
        // на время замера гейт открыт, чтобы видеть «сырой» шум; меряем ровно эти 3 секунды
        stopMicTest.setThreshold(-200);
        const measured = stopMicTest.measure(3000);
        for (let i = 3; i > 0; i--) {
          calBtn.textContent = `Молчите, стучите по клаве… ${i}`;
          await new Promise((r) => setTimeout(r, 1000));
        }
        const r = await Promise.race([measured, new Promise((_, rej) => setTimeout(() => rej(new Error("нет ответа")), 2000))]);
        const noise = r.maxDb;
        const db = Math.max(-75, Math.min(-15, Math.round(noise + 4)));
        apply(db);
        saveSettings();
        toast(`Шум был до ${Math.round(noise)} дБ — порог поставлен на ${db} дБ. Скажите что-нибудь: гейт должен открываться.`, "ok");
      } catch (e) {
        if (stopMicTest) stopMicTest.setThreshold(s.gateDb);
        toast("Не удалось замерить: " + e.message, "error");
      } finally {
        calBtn.disabled = false;
        calBtn.textContent = "Замерить шум";
      }
    };
    return h(
      "div.gate-box",
      null,
      h("label.field", { style: { marginBottom: "8px" } }, label, slider),
      h("div", { style: { display: "flex", gap: "12px", alignItems: "center", flexWrap: "wrap" } }, calBtn, h("span.muted.small", null, "Нажмите, 3 секунды молчите и постучите по клавиатуре — порог встанет чуть выше этого шума."))
    );
  }

  c.append(h("h3", null, "Обработка звука"));
  const restart = () => {
    saveSettings();
    voice.restartMic();
  };
  const advanced = h("details.settings-extra", { open: s.gate },
    h("summary", null, "Дополнительные настройки микрофона"),
    toggleRow("Порог включения микрофона", "Звук тише порога не передаётся.", s.gate, (value) => {
      s.gate = value;
      restart();
      renderSettings();
    }),
    s.gate ? gateControls() : null,
    toggleRow("Подавление эха", null, s.echoCancellation, (value) => {
      s.echoCancellation = value;
      restart();
    }),
    toggleRow("Автоматическая громкость микрофона", null, s.autoGainControl, (value) => {
      s.autoGainControl = value;
      restart();
    })
  );
  c.append(
    toggleRow("Шумоподавление", null, s.rnnoise || s.noiseSuppression, (enabled) => {
      s.rnnoise = enabled && noiseSuppressionSupported();
      s.noiseSuppression = enabled && !s.rnnoise;
      restart();
      renderSettings();
    }),
    advanced
  );

  // ---- фильтр голоса ----
  c.append(h("h3", null, "Фильтр голоса"));
  const fxGrid = h("div.fx-grid");
  const drawFx = () => {
    fxGrid.innerHTML = "";
    for (const [id, label, emoji] of VOICE_FILTERS)
      fxGrid.append(
        h(
          "button.fx-card" + ((s.voiceFilter || "none") === id ? ".sel" : ""),
          {
            onclick: async () => {
              if ((s.voiceFilter || "none") === id) return;
              s.voiceFilter = id;
              saveSettings();
              voice.restartMic();
              drawFx();
              if (stopPreview) {
                stopPreview.stop();
                stopPreview = null;
                await startPreview();
              }
            },
          },
          h("span.fx-emoji", null, emoji),
          h("span", null, label)
        )
      );
  };
  drawFx();
  const prevBtn = h("button.btn", null, "Послушать себя");
  const startPreview = async () => {
    const preview = await voicePreview({ ...voice.micConstraints(), echoCancellation: true }, { rnnoise: s.rnnoise, filter: s.voiceFilter, gain: s.inputVolume }, s.outputDevice);
    if (!prevBtn.isConnected) return preview.stop();
    stopPreview = preview;
    prevBtn.textContent = "Остановить";
    prevBtn.classList.add("btn-primary");
  };
  prevBtn.onclick = async () => {
    if (stopPreview) {
      stopPreview.stop();
      stopPreview = null;
      prevBtn.textContent = "Послушать себя";
      prevBtn.classList.remove("btn-primary");
      return;
    }
    try {
      await startPreview();
    } catch (e) {
      toast("Не удалось включить микрофон: " + e.message, "error");
    }
  };
  c.append(
    fxGrid,
    h(
      "div",
      { style: { display: "flex", gap: "12px", alignItems: "center", marginTop: "10px", flexWrap: "wrap" } },
      prevBtn
    )
  );

}

function settingsVideo(c) {
  const s = S.settings;
  const camSel = h("div");
  c.append(h("h2", null, "Камера и экран"), h("label.field", null, h("span", null, "Камера"), camSel));
  const fillCameras = async () => {
    let devs = [];
    try {
      devs = await navigator.mediaDevices.enumerateDevices();
    } catch {}
    const cams = [["", "По умолчанию"], ...devs.filter((d) => d.kind === "videoinput" && d.deviceId).map((d, i) => [d.deviceId, d.label || `Камера ${i + 1}`])];
    camSel.innerHTML = "";
    camSel.append(
      select(cams, s.videoDevice || "", async (v) => {
        s.videoDevice = v;
        saveSettings();
        // включённую камеру сразу переключаем на новую
        if (voice.cameraStream && (await voice.startCamera())) renderStage();
      })
    );
  };
  fillCameras();
  c.append(h("h3", null, "Демонстрация экрана"),
    toggleRow("Звук трансляции", "При выборе вкладки или экрана разрешите передачу звука.", s.screenAudio, value => {
      s.screenAudio = value;
      saveSettings();
      if (voice.screenStream) {
        const sound = voice.screenAudioTrack();
        if (sound) sound.enabled = value;
        else if (value) toast("Запустите трансляцию заново и выберите источник со звуком.");
        renderStage();
      }
    }));
  c.append(
    h(
      "label.field",
      null,
      h("span", null, "Качество"),
      select(
        [
          ["720p30", "720p, 30 FPS"],
          ["1080p30", "1080p, 30 FPS"],
          ["1080p60", "1080p, 60 FPS (игры)"],
          ["1440p30", "1440p, 30 FPS"],
        ],
        s.screenQuality,
        (v) => ((s.screenQuality = v), saveSettings())
      )
    )
  );
}

function keyLabel(code) {
  return code.replace(/^Key/, "").replace(/^Digit/, "").replace("Backquote", "`").replace("Space", "Пробел").replace("ControlLeft", "Left Ctrl").replace("ShiftLeft", "Left Shift").replace("AltLeft", "Left Alt");
}

// ---------- профиль и аватарка ----------

function profileColor(nick) {
  return S.bannerColors?.get(nick.toLowerCase()) || avatarColor(nick);
}

function bannerImage(nick) {
  const url = S.bannerImages.get(nick.toLowerCase());
  return url ? 'url("' + encodeURI(url) + '")' : "none";
}

function profileBanner(nick, className, ...children) {
  return h("div." + className, {
    dataset: { profileBanner: nick.toLowerCase() }, style: { backgroundColor: profileColor(nick), backgroundImage: bannerImage(nick) },
  }, ...children);
}

function editProfileColor(nick) {
  let chosen = S.bannerColors?.get(nick.toLowerCase()) || "";
  const preview = h("div.banner-preview", null, avatar(nick, 56));
  const custom = h("input", { type: "color", "aria-label": "Свой цвет" });
  const reset = h("button.btn.btn-link", { onclick: () => choose("") }, "По умолчанию");
  const colors = [
    ["#eb459e", "Розовый"], ["#e24b50", "Красный"], ["#ed852f", "Оранжевый"],
    ["#36a269", "Зелёный"], ["#0891b2", "Бирюзовый"], ["#4078df", "Синий"],
    ["#8855d9", "Фиолетовый"], ["#444958", "Графитовый"],
  ];
  const swatches = colors.map(([color, name]) => h("button.banner-swatch", {
    title: name, "aria-label": name, style: { backgroundColor: color }, onclick: () => choose(color),
  }));
  function choose(color) {
    chosen = color;
    const value = color || avatarColor(nick);
    preview.style.backgroundColor = value;
    if (custom.value !== value) custom.value = value;
    reset.disabled = !color;
    swatches.forEach((button, i) => button.setAttribute("aria-pressed", String(colors[i][0] === value)));
  }
  custom.oninput = () => choose(custom.value);
  choose(chosen);
  modal({
    title: "Цвет фона профиля",
    body: [preview, h("div.banner-swatches", null, swatches),
      h("div.banner-custom", null, h("label", null, custom, "Свой цвет"), reset)],
    okText: "Сохранить",
    onOk: () => {
      if (chosen === (S.bannerColors?.get(nick.toLowerCase()) || "")) return;
      if (!send("set-banner-color", { text: chosen })) {
        toast("Нет связи с сервером.", "error");
        return false;
      }
    },
  });
}

function settingsProfile(c) {
  const nick = S.me.nickname;
  const has = !!S.avatars[nick.toLowerCase()];
  const hasBanner = S.bannerImages.has(nick.toLowerCase());
  const picker = banner => {
    const field = h("input", { type: "file", accept: "image/png,image/jpeg,image/gif,image/webp,.jpeg,.jpg,.jfif", hidden: true });
    field.onchange = async () => {
      const file = field.files[0];
      field.value = "";
      if (!file) return;
      const owner = S.me.id;
      try {
        await editProfileImage(file, banner, modal, async (prepared, signal) => {
          if (!S.ready || S.me.id !== owner) throw Error("Войдите заново.");
          const holder = {};
          signal.addEventListener("abort", () => holder.xhr?.abort(), { once: true });
          const result = await upload(prepared, () => {}, holder, 0);
          if (!signal.aborted && (S.me.id !== owner || !send(banner ? "set-banner" : "set-avatar", { text: result.url }))) {
            throw Error("Соединение прервано. Попробуйте ещё раз.");
          }
        });
      } catch (e) {
        toast(e.message, "error");
      }
    };
    return field;
  };
  const input = picker(false);
  const bannerInput = picker(true);
  const big = avatar(nick, 96);
  big.style.cursor = "pointer";
  big.title = "Сменить аватарку";
  big.onclick = () => input.click();
  c.append(
    h("h2", null, "Профиль"),
    h(
      "div.profile-edit",
      null,
      profileBanner(nick, "profile-edit-banner",
        h("button.btn.btn-sm.banner-change", { onclick: () => bannerInput.click() },
          h("span", { html: icon("edit", 15) }), hasBanner ? "Сменить баннер" : "Добавить баннер"),
        hasBanner
          ? h("button.btn.btn-sm.banner-change", { onclick: () => send("set-banner", { text: "" }) }, "Убрать")
          : h("button.btn.btn-sm.banner-change", { onclick: () => editProfileColor(nick) }, "Цвет фона")),
      h(
        "div.profile-edit-body",
        null,
        big,
        h("div", { style: { flex: 1, minWidth: 0 } }, h("div.profile-edit-name", null, nick)),
        h(
          "div",
          { style: { display: "flex", gap: "8px", flexWrap: "wrap" } },
          h("button.btn.btn-primary", { onclick: () => input.click() }, "Сменить аватарку"),
          has ? h("button.btn", { onclick: () => send("set-avatar", { text: "" }) }, "Убрать") : null
        )
      )
    ),
    bannerInput, input
  );
  const current = h("input", { type: "password", required: true, autocomplete: "current-password", maxlength: 256 });
  const next = h("input", { type: "password", required: true, autocomplete: "new-password", minlength: 4, maxlength: 256 });
  c.append(
    h("h3", null, "Смена пароля"),
    h("form.feature-account-form.profile-password", {
      onsubmit: (event) => {
        event.preventDefault();
        if (next.value === current.value) {
          toast("Новый пароль совпадает с текущим.", "error");
          next.focus();
          return;
        }
        send("account-password-change", { password: current.value, accountPassword: next.value });
      },
    },
    h("label.field", null, h("span", null, "Текущий пароль"), current),
    h("label.field", null, h("span", null, "Новый пароль · от 4 символов"), next),
    h("p.muted.small", null, "На других устройствах понадобится войти заново."),
    h("button.btn.btn-primary", { type: "submit" }, "Сменить пароль")),
  );
}

/** Квадратная обрезка до 256px; анимированные GIF небольшого размера оставляем как есть. */
function settingsLook(c) {
  c.append(h("h2", null, "Внешний вид"));
  const groups = [
    ["theme", "Тема", [["dark", "Тёмная"], ["light", "Светлая"]]],
    ["design", "Дизайн", DESIGNS],
    ["palette", "Палитра", PALETTES],
  ];
  for (const [key, title, options] of groups) {
    c.append(h("h3", null, title));
    const group = h("div.settings-options", { role: "group", "aria-label": title });
    for (const [id, label] of options) {
      const active = S.settings[key] === id;
      group.append(h("button.radio-row" + (active ? ".sel" : ""), {
        type: "button", "aria-pressed": String(active), dataset: { settingsControl: key + "-" + id },
        onclick: () => {
          S.settings[key] = id;
          saveSettings();
          applyTheme();
          renderSettings();
        },
      }, h("span.menu-check" + (active ? ".on" : "")), label,
      key === "palette" ? h("span.palette-preview", { dataset: { sample: id }, "aria-hidden": "true" }) : null));
    }
    c.append(group);
  }
}

const PALETTES = [
  ["default", "Обычная"],
  ["twilight", "Сумерки"],
  ["frogs", "🐸 Жабки"],
  ["sheep", "🐑 Овечки"],
  ["beer", "🍺 Пивная"],
];

const DESIGNS = [
  ["islands", "Острова"],
  ["classic", "Классический"],
];

function settingsNotify(c) {
  c.append(h("h2", null, "Уведомления"));
  c.append(
    h("h3", null, "Звуки"),
    toggleRow("Звуки чата", "Звонки, микрофон и упоминания.", S.settings.sounds, (v) => ((S.settings.sounds = v), saveSettings())),
    toggleRow("Звук личных сообщений", "Работает независимо от звуков чата.", S.settings.dmSound, (v) => {
      S.settings.dmSound = v;
      saveSettings();
      if (v) sfx("dm");
    }),
    toggleRow("Вход в другие голосовые каналы", "Сигнал, когда кто-то входит в другой канал. Требует включённых звуков чата.", S.settings.voicePing, (v) => ((S.settings.voicePing = v), saveSettings())),
    h("h3", null, "На рабочем столе"),
    toggleRow("Показывать упоминания", "Когда окно чата свёрнуто.", S.settings.notifications, async (v) => {
      if (v && "Notification" in window && Notification.permission !== "granted") {
        const p = await Notification.requestPermission();
        if (p !== "granted") {
          toast("Браузер запретил уведомления.", "error");
          v = false;
          renderSettings();
        }
      }
      S.settings.notifications = v;
      saveSettings();
    })
  );
}

function settingsKeys(c) {
  c.append(h("h2", null, "Горячие клавиши"));
  if (isDesktop) {
    const info = desktopInfo();
    if (info) desktopShortcuts(c, info);
    else c.append(h("p.muted", null, "Нет связи с приложением. Перезапустите его, чтобы настроить глобальные клавиши."));
    c.append(h("h3", null, "В окне чата"));
  }
  const rows = [
    ["Ctrl + Shift + M", "Выключить / включить микрофон"],
    ["Ctrl + Shift + D", "Выключить / включить звук"],
    ["Alt + ↑ / ↓", "Предыдущий / следующий текстовый канал"],
    ["↑ (в пустом поле)", "Изменить своё последнее сообщение"],
    ["Shift + Enter", "Новая строка"],
    ["Shift + клик по 🗑", "Удалить без подтверждения"],
    ["Esc", "Закрыть окно / отменить ответ"],
  ];
  for (const [k, d] of rows) c.append(h("div.toggle-row", null, h("div.t", null, d), h("span.keybind", { style: { display: "inline-flex", alignItems: "center" } }, k)));
  const formatting = h("details.settings-extra", null, h("summary", null, "Разметка сообщений"));
  c.append(formatting);
  formatting.append(h("div.info-box", { html: "<b>**жирный**</b> · <i>*курсив*</i> · <u>__подчёркнутый__</u> · <s>~~зачёркнутый~~</s> · ||спойлер|| · `код` · ```блок кода``` · &gt; цитата · @ник" }));
}

// ---------- приложение (только в десктопе) ----------

function desktopShortcuts(c, info) {
  const setOptions = (patch) =>
    desktopInvoke("desktop_set_options", { pttReleaseMs: desktopInfo().pttReleaseMs, pttSound: desktopInfo().pttSound, ...patch })
      .then(refreshDesktopInfo)
      .catch((e) => toast("Не удалось сохранить: " + e, "error"));

  c.append(h("h3", null, "Глобальные клавиши"));
  const actions = [
    ["ptt", "Рация", "Микрофон открыт, пока клавиша зажата"],
    ["mute", "Включить или выключить микрофон", ""],
    ["deafen", "Включить или выключить звук", ""],
  ];
  for (const [action, title, desc] of actions) {
    const b = info.bindings && info.bindings[action];
    const kb = h("button.keybind", null, b ? b.name : "Не назначена");
    kb.onclick = async () => {
      kb.classList.add("recording");
      kb.textContent = "Нажмите клавишу… (Esc — отмена)";
      // пока приложение ловит нажатие, страница его не обрабатывает (иначе Esc закроет настройки)
      const block = (e) => {
        e.preventDefault();
        e.stopPropagation();
      };
      window.addEventListener("keydown", block, true);
      window.addEventListener("keyup", block, true);
      try {
        await desktopInvoke("desktop_record_binding", { action });
      } catch (e) {
        toast("Не удалось назначить клавишу: " + e, "error");
      }
      setTimeout(() => {
        window.removeEventListener("keydown", block, true);
        window.removeEventListener("keyup", block, true);
      }, 400);
      await refreshDesktopInfo();
      if (settingsSection === "keys") renderSettings();
    };
    const clear = b
      ? h(
          "button.btn.btn-sm",
          {
            onclick: async () => {
              await desktopInvoke("desktop_clear_binding", { action }).catch((e) => toast(String(e), "error"));
              await refreshDesktopInfo();
              renderSettings();
            },
          },
          "Снять"
        )
      : null;
    c.append(
      h(
        "div.toggle-row",
        null,
        h("div", null, h("div.t", null, title), desc ? h("div.d", null, desc) : null),
        h("div", { style: { display: "flex", gap: "8px", alignItems: "center" } }, clear, kb)
      )
    );
  }

  if (info.bindings?.ptt) {
    const relText = (ms) => "Задержка выключения микрофона · " + ms + " мс";
    const relLabel = h("span", null, relText(info.pttReleaseMs));
    const rel = h("input", { type: "range", min: 0, max: 1000, step: 10, value: info.pttReleaseMs });
    rel.oninput = () => (relLabel.textContent = relText(rel.value));
    rel.onchange = () => setOptions({ pttReleaseMs: +rel.value });
    c.append(h("label.field", { style: { marginTop: "16px" } }, relLabel, rel),
      toggleRow("Звук рации", null, info.pttSound, (v) => setOptions({ pttSound: v })));
  }
}

function settingsApp(c) {
  const info = desktopInfo();
  c.append(h("h2", null, "Приложение для ПК"));
  if (!info) {
    c.append(h("p.muted", null, "Нет связи с приложением. Перезапустите ZALUPA228."));
    return;
  }
  const sc = h("button.btn", null, info.shortcut ? "Создать заново" : "Создать ярлык");
  sc.onclick = async () => {
    sc.disabled = true;
    try {
      await desktopInvoke("desktop_create_shortcut");
      toast("Ярлык ZALUPA228 появился на рабочем столе.", "ok");
      await refreshDesktopInfo();
      if (settingsSection === "app") renderSettings();
    } catch (e) {
      toast("Не удалось создать ярлык: " + e, "error");
      sc.disabled = false;
    }
  };
  c.append(
    h(
      "div.toggle-row",
      null,
      h("div", null, h("div.t", null, "Ярлык на рабочем столе"), h("div.d", null, info.shortcut ? "Создан" : "Не создан")),
      sc
    )
  );

  c.append(
    h("h3", null, "Сервер"),
    h("div.toggle-row", null, h("div", null, h("div.t", null, info.name || info.server || "—"), h("div.d", null, info.server || "")), h("button.btn", { onclick: () => desktopInvoke("desktop_change_server").catch(() => {}) }, "Сменить сервер…"))
  );

  const upd = h("button.btn", null, "Проверить обновления");
  upd.onclick = async () => {
    upd.disabled = true;
    upd.textContent = "Проверяю…";
    try {
      const r = await desktopInvoke("desktop_check_update");
      if (!r || !r.available) toast("Установлена последняя версия.", "ok");
    } catch (e) {
      toast("Не удалось проверить обновления: " + e, "error");
    }
    upd.disabled = false;
    upd.textContent = "Проверить обновления";
  };
  c.append(h("h3", null, "Версия"), h("div.toggle-row", null, h("div.t", null, `ZALUPA228 Desktop ${info.version}`), upd));
}

const isAdminSection = () => settingsSection === "admin" || settingsSection.startsWith("adm-");

// подразделы администрирования: [id, название, пояснение, отрисовка]; видны только при нужном праве
function adminTabs() {
  const tabs = [];
  if (can("invites")) tabs.push(["adm-access", "Приглашения", "", settingsAccess]);
  if (can("mute") || can("kick"))
    tabs.push([
      "adm-people",
      "Участники и баны",
      "",
      (c) => {
        settingsMembers(c);
        if (can("kick")) settingsBans(c);
      },
    ]);
  if (can("admin")) tabs.push(["adm-roles", "Роли и права", "", settingsRoles]);
  if (can("admin")) {
    tabs.push(["adm-accounts", "Сброс пароля", "", settingsAccounts]);
    tabs.push(["adm-stats", "Статистика голоса", "", settingsStats]);
  }
  if (!can("admin") && can("create_labels")) tabs.push(["adm-labels", "Метки", "Создание цветных меток для папок.", settingsRoleCreate]);
  if (can("channels") || can("create_folders")) tabs.push(["adm-channels", "Каналы и папки", "", settingsChannels]);
  if (can("admin")) tabs.push(["adm-ai", "ИИ-бот", "", settingsAI]);
  if (can("admin")) tabs.push(["adm-backup", "Резервные копии", "", settingsBackup]);
  return tabs;
}

const firstAdminTab = () => (adminTabs()[0] || ["admin"])[0];

function settingsBackup(c) {
  c.append(
    h(
      "p.muted",
      null,
      "Сервер хранит 7 ежедневных копий базы. В архив для скачивания входят база и загруженные файлы."
    ),
    h("button.btn.btn-primary", { onclick: () => send("backup-download") }, "Скачать резервную копию")
  );
}

function settingsAdmin(c) {
  c.append(h("h2", null, "Вход для администратора"));
  const pw = h("input.input", { type: "password", required: true, autocomplete: "current-password" });
  c.append(h("form.feature-account-form", {
    onsubmit: (event) => {
      event.preventDefault();
      send("admin-login", { password: pw.value });
      pw.value = "";
    },
  }, h("label.field", null, h("span", null, "Пароль администратора сервера"), pw),
  h("button.btn.btn-primary", { type: "submit" }, "Войти как администратор")));
  setTimeout(() => pw.focus());
}

function settingsAccounts(c) {
  const nick = h("input", { maxlength: 32, autocomplete: "off", required: true, list: "accountMembers" });
  const pw = h("input", { type: "password", minlength: 4, maxlength: 256, autocomplete: "new-password", required: true });
  c.append(h("p.muted", null, "Задайте участнику новый пароль. Это завершит все его сеансы."), h("form.feature-account-form", {
    onsubmit: (e) => {
      e.preventDefault();
      const name = nick.value.trim();
      if (!name) return nick.focus();
      modal({
        title: "Сбросить пароль?",
        body: h("p", null, "Пользователь «" + name + "» будет отключён на всех устройствах."),
        okText: "Сбросить пароль",
        danger: true,
        onOk: () => {
          if (send("account-password-set", { name, accountPassword: pw.value })) pw.value = "";
        },
      });
    },
  }, h("label.field", null, h("span", null, "Ник участника"), nick),
    h("datalist#accountMembers", null, (S.members || []).map((m) => h("option", { value: m.nickname }))),
    h("label.field", null, h("span", null, "Новый пароль · от 4 символов"), pw), h("button.btn.btn-primary", { type: "submit" }, "Сбросить пароль")));
}

function settingsChannels(c) {
  const manageChannels = can("channels");
  const manageFolders = can("admin");
  const rowMenuButton = (label, open) => h("button.icon-btn.channel-admin-menu", {
    type: "button", "aria-label": label, title: label, html: icon("more", 18), onclick: open,
  });
  const groups = new Map();
  for (const ch of S.channels) {
    const key = ch.folderId || 0;
    if (!groups.has(key)) groups.set(key, []);
    groups.get(key).push(ch);
  }
  const adminRow = (ch) => {
    const voice = ch.kind === "voice";
    return h("li.channel-admin-row", null,
      h("span.channel-admin-type", { title: voice ? "Голосовой канал" : "Текстовый канал", html: icon(voice ? "speaker" : "hash", 18) }),
      h("span.channel-admin-name", null, ch.name),
      ch.access ? channelLock() : null,
      manageChannels ? rowMenuButton("Действия канала " + ch.name, (e) => channelMenu(e, ch, e.currentTarget)) : null,
    );
  };
  const groupCard = (folder) => {
    const channels = groups.get(folder?.id || 0) || [];
    return h("section.channel-admin-group", null,
      h("header.channel-admin-group-header", null,
        h("span.channel-admin-group-icon", { html: icon(folder ? "folder" : "hash", 20) }),
        h("div.channel-admin-group-name", null,
          h("h3", null, folder?.name || "Вне папок"),
          folder ? channelRoleTags(folder) : null),
        h("span.channel-admin-count", { "aria-label": "Каналов: " + channels.length, title: "Каналов" }, channels.length),
        folder?.access ? channelLock() : null,
        folder && manageFolders ? rowMenuButton("Действия папки " + folder.name, (e) => folderMenu(folder, e.currentTarget)) : null,
      ),
      channels.length ? h("ul.channel-admin-rows", null,
        [...channels.filter((ch) => ch.kind === "text"), ...channels.filter((ch) => ch.kind === "voice")].map(adminRow))
        : h("p.channel-admin-empty", null, folder ? "В папке пока нет каналов." : "Каналов пока нет."),
    );
  };
  const toolbar = h("div.channel-admin-toolbar", null,
    manageChannels ? h("button.btn.btn-primary", { type: "button", onclick: () => createChannelDialog("text") },
      h("span", { html: icon("plus", 16) }), "Создать канал") : null,
    can("create_folders") ? h("button.btn", { type: "button", onclick: () => folderNameDialog() },
      h("span", { html: icon("folder", 16) }), "Создать папку") : null,
  );
  const folders = S.folders || [];
  const outside = groups.get(0) || [];
  c.append(toolbar, h("div.channel-admin-groups", null,
    folders.map(groupCard),
    outside.length || !folders.length ? groupCard(null) : null,
  ));
}

function deleteMemberDialog(nickname) {
  const confirm = h("input.input", { autocomplete: "off", placeholder: nickname });
  modal({
    title: "Удалить аккаунт навсегда?",
    body: [
      h("p", null, "Аккаунт, роль и доступ будут удалены без возможности восстановления. Сообщения останутся, ник нельзя будет занять снова."),
      h("label.field", null, h("span", null, "Введите ник для подтверждения · " + nickname), confirm),
    ],
    okText: "Удалить навсегда", danger: true,
    init: (box) => {
      const button = $(".modal-foot .btn-danger", box);
      button.disabled = true;
      confirm.oninput = () => { button.disabled = confirm.value !== nickname; };
    },
    onOk: () => confirm.value === nickname && send("member-delete", { name: nickname, text: confirm.value }),
  });
}

function settingsMembers(c) {
  const online = onlineMembers().filter(u => u.nickname !== S.bot);
  const known = new Set(online.map(u => u.nickname.toLowerCase()));
  const users = [...online, ...S.members.filter(m => !known.has(m.nickname.toLowerCase()) && m.nickname !== S.bot).map(m => ({ ...m, offline: true }))];
  if (!can("kick")) users.splice(online.length);
  const search = h("input.input.member-search", { type: "search", placeholder: "Поиск по нику", "aria-label": "Поиск по нику" });
  const list = h("div.admin-list.member-directory");
  const title = h("h3");
  c.append(title, search, list);
  search.oninput = () => {
    const query = search.value.trim().toLowerCase();
    const matches = users.filter(u => u.nickname.toLowerCase().includes(query));
    for (const ban of $$(".ban-row", c)) ban.hidden = !ban.dataset.nick.includes(query);
    title.textContent = "Участники · " + matches.length;
    list.replaceChildren();
    if (!matches.length) list.append(h("p.muted.small", null, "Участник не найден."));
    for (const u of matches) {
      const key = u.nickname.toLowerCase();
      const me = key === S.me.nickname.toLowerCase();
      const current = S.userRoles[key] || 0;
      const role = S.roles.find(r => r.id === current);
      const status = u.offline ? "Не в сети" : channelById(u.voiceChannelId)?.name || "В сети";
      const head = h(me ? "div.admin-row" : "summary.admin-row", null,
        avatar(u.nickname, 28), h("span.name", null, u.nickname, me ? " (вы)" : "", h("span.small.muted", null, status)),
        role ? h("span.member-role", null, role.name) : null,
        me ? null : h("span", { html: icon("chevron", 16) }));
      if (me) { list.append(head); continue; }
      const row = h("details.member-actions", null, head);
      row.dataset.nick = key;
      row.ontoggle = () => {
        if (!row.open || row.children.length > 1) return;
        const actions = h("div.member-controls");
        if (can("admin") && S.roles.length) {
          const options = [["0", "Без роли"], ...S.roles.map(r => [String(r.id), r.name])];
          actions.append(h("label", null, "Роль", select(options, String(current), id => send("role-assign", { name: u.nickname, id: Number(id) }))));
        }
        if (!u.offline && can("mute")) {
          actions.append(h("button.btn.btn-sm", { onclick: () => send("server-mute", { sessionId: u.id, value: !u.serverMuted }) }, u.serverMuted ? "Включить звук" : "Заглушить"));
          if (u.voiceChannelId) actions.append(h("button.btn.btn-sm", { onclick: () => send("disconnect-voice", { sessionId: u.id }) }, "Из голоса"));
        }
        if (!u.offline && can("kick")) actions.append(h("button.btn.btn-sm", { onclick: () => send("kick", { sessionId: u.id }) }, "Выгнать"));
        if (can("kick")) actions.append(h("button.btn.btn-sm", { onclick: () => banDialog(u) }, "Забанить"));
        if (can("admin") && !u.admin) actions.append(h("button.btn.btn-sm.btn-danger", { onclick: () => deleteMemberDialog(u.nickname) }, "Удалить навсегда"));
        row.append(actions);
      };
      list.append(row);
    }
  };
}

// ---------- баны ----------

function settingsBans(c) {
  if (!S.bansRequested) {
    S.bansRequested = true;
    send("bans");
  }
  c.append(h("h3", null, "Баны"));
  const list = S.bans || [];
  if (!list.length) {
    c.append(h("p.muted.small", null, "Заблокированных участников нет."));
    return;
  }
  const ul = h("div.admin-list");
  for (const b of list) {
    ul.append(
      h(
        "div.admin-row.ban-row",
        { "data-nick": b.nick.toLowerCase() },
        avatar(b.nick, 24),
        h("span.name", null, b.nick, h("span.muted.small", null, `  · забанил ${b.createdBy || "—"}, ${fmtFull(b.createdAt)}`)),
        h("button.btn.btn-sm", { onclick: () => send("unban", { id: b.id }) }, "Разбанить"),
        can("admin") ? h("button.btn.btn-sm.btn-danger", { onclick: () => deleteMemberDialog(b.nick) }, "Удалить навсегда") : null
      )
    );
  }
  c.append(ul);
}

// ---------- ИИ ----------

function settingsAI(c) {
  if (!S.aiRequested) {
    S.aiRequested = true;
    send("ai-settings");
  }
  const st = S.aiSettings || { configured: false, enabled: true };
  const key = h("input.input", { "aria-label": "Ключ API DeepSeek", type: "password", placeholder: st.configured ? "Ключ сохранён — вставьте новый, чтобы заменить" : "Ключ API DeepSeek (sk-…)", autocomplete: "off" });
  let enabled = st.enabled;
  c.append(
    h("h3", null, "Ответы в чате"),
    toggleRow("Отвечать на @ai", st.configured ? "Ключ сохранён на сервере." : "Сначала вставьте ключ.", enabled, (v) => (enabled = v)),
    h(
      "div",
      { style: { display: "flex", gap: "8px", maxWidth: "560px", marginTop: "8px" } },
      key,
      h("button.btn.btn-primary", { onclick: () => (send("ai-config", { text: key.value, value: enabled }), (key.value = ""), toast("Настройки ИИ сохранены.", "ok")) }, "Сохранить"),
      st.configured ? h("button.btn.btn-danger", { onclick: () => send("ai-config", { kind: "clear", value: false }) }, "Удалить ключ") : null
    )
  );

  // ---- картинки ----
  const vis = st.vision || {};
  const presets = [
    ["Gemini (Google)", "https://generativelanguage.googleapis.com/v1beta/openai/chat/completions", "gemini-2.5-flash", "Ключ бесплатно: aistudio.google.com → Get API key"],
    ["OpenRouter", "https://openrouter.ai/api/v1/chat/completions", "google/gemini-2.5-flash", "openrouter.ai → Keys; подойдёт любая модель с картинками"],
    ["OpenAI", "https://api.openai.com/v1/chat/completions", "gpt-4o-mini", "platform.openai.com → API keys"],
  ];
  const vUrl = h("input.input", { "aria-label": "Адрес API", placeholder: "https://…/chat/completions", value: vis.url || presets[0][1], autocomplete: "off" });
  const vModel = h("input.input", { "aria-label": "Модель", placeholder: "Модель", value: vis.model || presets[0][2], autocomplete: "off", style: { maxWidth: "240px" } });
  const vKey = h("input.input", { "aria-label": "Ключ API для изображений", type: "password", placeholder: vis.hasKey ? "Ключ сохранён — вставьте новый, чтобы заменить" : "Ключ API", autocomplete: "off" });
  const hint = h("p.muted.small", { style: { margin: "4px 0 0" } }, (presets.find((p) => p[1] === vUrl.value) || [])[3] || "");
  const presetRow = h("div.ai-presets");
  const drawPresets = () => {
    presetRow.innerHTML = "";
    for (const [name, url, model, tip] of presets)
      presetRow.append(
        h(
          "button.btn.btn-sm" + (vUrl.value === url ? ".btn-primary" : ""),
          {
            onclick: () => {
              vUrl.value = url;
              vModel.value = model;
              hint.textContent = tip;
              drawPresets();
            },
          },
          name
        )
      );
  };
  drawPresets();
  c.append(
    h("h3", { style: { marginTop: "28px" } }, "Распознавание изображений"),
    presetRow,
    h("div", { style: { display: "flex", gap: "8px", maxWidth: "560px", marginTop: "8px" } }, vUrl, vModel),
    h(
      "div",
      { style: { display: "flex", gap: "8px", maxWidth: "560px", marginTop: "8px" } },
      vKey,
      h("button.btn.btn-primary", { onclick: () => (send("ai-vision", { url: vUrl.value, model: vModel.value, text: vKey.value }), (vKey.value = ""), toast("Модель для картинок сохранена.", "ok")) }, "Сохранить"),
      vis.hasKey ? h("button.btn.btn-danger", { onclick: () => send("ai-vision", { kind: "clear" }) }, "Отключить") : null
    ),
    hint
  );

  // ---- память ----
  if (!S.aiMemoryRequested) {
    S.aiMemoryRequested = true;
    send("ai-memory");
  }
  const mem = S.aiMemory || [];
  c.append(h("h3", { style: { marginTop: "28px" } }, "Память"));
  if (!mem.length) {
    c.append(h("p.muted", null, "Сохранённых заметок нет."));
    return;
  }
  const byNick = new Map();
  for (const m of mem) {
    const k = m.nickname.toLowerCase();
    if (!byNick.has(k)) byNick.set(k, []);
    byNick.get(k).push(m);
  }
  const list = h("div.admin-list");
  for (const items of byNick.values()) {
    const nick = items[0].nickname;
    const color = nickRoleColor(nick);
    list.append(
      h(
        "div.mem-group",
        null,
        h(
          "div.mem-head",
          null,
          h("b", color ? { style: { color } } : null, nick),
          h("button.btn.btn-link.small", { onclick: () => send("ai-memory-delete", { name: nick }) }, "Забыть всё")
        ),
        ...items.map((m) =>
          h(
            "div.admin-row",
            null,
            h("span.name", { title: `Попросил ${m.createdBy} · ${fmtFull(m.createdAt)}`, style: { whiteSpace: "normal" } }, m.note),
            h("button.icon-btn.danger", { html: icon("trash", 16), title: "Удалить заметку", onclick: () => send("ai-memory-delete", { id: m.id }) })
          )
        )
      )
    );
  }
  c.append(list);
}

// ---------- роли ----------

// переключатели прав роли; onChange получает новый список
function permChips(perms, onChange) {
  const cur = new Set(perms);
  const wrap = h("span.perm-chips");
  const draw = () => {
    wrap.innerHTML = "";
    for (const p of PERM_ORDER) {
      wrap.append(
        h(
          "button.perm-chip" + (cur.has(p) ? ".on" : "") + (p === "admin" ? ".danger" : ""),
          {
            title: p === "admin" ? "Может всё: роли, ключи, баны, ИИ, резервные копии" : PERM_LABELS[p],
            "aria-pressed": String(cur.has(p)),
            onclick: (e) => {
              e.stopPropagation();
              cur.has(p) ? cur.delete(p) : cur.add(p);
              draw();
              onChange(PERM_ORDER.filter((x) => cur.has(x)));
            },
          },
          PERM_LABELS[p]
        )
      );
    }
  };
  draw();
  return wrap;
}

function labelVisibilityDialog(role) {
  const current = S.labelRules[role.id];
  const restricted = h("input", { type: "checkbox", checked: !!current });
  const requiredRole = select([
    ["", "Выберите роль"],
    ...S.roles.map(({ id, name }) => [String(id), name]),
  ], String(current?.roleId || ""), () => {});
  const channels = h("div.channel-access-list");
  for (const folder of [{ id: 0, name: "Вне папок" }, ...S.folders]) {
    const items = S.channels.filter((ch) => (ch.folderId || 0) === folder.id);
    if (!items.length) continue;
    channels.append(h("p.muted.small.label-rule-folder", null, folder.name));
    for (const ch of items) {
      const input = h("input", { type: "checkbox", value: ch.id, checked: !!current?.channelIds.includes(ch.id) });
      channels.append(h("label.channel-access-check", null, input,
        h("span", { html: icon(ch.kind === "voice" ? "speaker" : "hash", 14) }), ch.name));
    }
  }
  const error = h("p.form-error", { role: "alert", hidden: true });
  const options = h("div.label-rule-options", { hidden: !restricted.checked },
    h("label.field", null, h("span", null, "Обязательная роль"), requiredRole),
    h("fieldset.channel-access-options", null, h("legend", null, "Доступ хотя бы к одному каналу"), channels),
    error);
  restricted.onchange = () => { options.hidden = !restricted.checked; };
  modal({
    title: "Видимость метки «" + role.name + "»",
    body: [h("label.channel-access-check.channel-access-switch", null, restricted, h("strong", null, "Показывать по условию")),
      h("p.muted.small", null, "Участнику нужна выбранная роль и доступ хотя бы к одному из отмеченных каналов. Условие меняет только видимость метки в списке папок."),
      options],
    okText: "Сохранить",
    onOk: () => {
      const channelIds = $$("input:checked", channels).map((el) => Number(el.value));
      if (restricted.checked && (!requiredRole.value || !channelIds.length)) {
        error.textContent = requiredRole.value ? "Выберите хотя бы один канал." : "Выберите обязательную роль.";
        error.hidden = false;
        return false;
      }
      send("role-label-visibility", { id: role.id, value: restricted.checked, requiredRoleId: Number(requiredRole.value), channelIds });
    },
  });
}

function settingsRoles(c) {
  c.append(toggleRow("Создание каналов по правам", null, S.channelCreateRestricted,
    (value) => send("channel-create-policy", { value })));
  const list = h("div.admin-list");
  for (const r of S.roles || []) {
    const count = S.members.filter(m => S.userRoles[m.nickname.toLowerCase()] === r.id).length;
    list.append(
      h(
        "div.admin-row",
        null,
        h("span.role-dot", { style: { background: r.color } }),
        h("span.name", { style: { color: r.color, fontWeight: 600 } }, r.name, h("span.muted.small", { style: { fontWeight: 400 } }, `  · ${count}`)),
        permChips(r.perms || [], (perms) => send("role-perms", { id: r.id, keys: perms })),
        h("button.icon-btn", {
          html: icon("eye", 18), title: "Видимость метки", "aria-label": "Видимость метки " + r.name,
          onclick: () => labelVisibilityDialog(r),
        }),
        h("button.icon-btn", { html: icon("up", 18), title: "Выше", onclick: () => send("role-move", { id: r.id, dir: -1 }) }),
        h("button.icon-btn", { html: icon("down", 18), title: "Ниже", onclick: () => send("role-move", { id: r.id, dir: 1 }) }),
        h("button.icon-btn.danger", {
          html: icon("trash", 18),
          title: "Удалить роль",
          onclick: () =>
            modal({
              title: "Удалить роль",
              body: h("p", null, `Удалить роль «${r.name}»? У всех, у кого она есть, роль снимется.`),
              okText: "Удалить",
              danger: true,
              onOk: () => send("role-delete", { id: r.id }),
            }),
        })
      )
    );
  }
  if ((S.roles || []).length) c.append(list);
  c.append(h("h3", null, "Новая роль"));
  settingsRoleCreate(c);
}

function settingsRoleCreate(c) {
  const admin = can("admin");
  const item = admin ? "роли" : "метки";
  const name = h("input.input", { placeholder: `Название ${item}`, "aria-label": `Название ${item}`, maxlength: 32 });
  const color = h("input.role-color", { type: "color", value: "#22d3ee", title: "Свой цвет" });
  // готовые цвета — чтобы не ковыряться в палитре; последний кружок — своя палитра
  const swatches = h("div.color-swatches");
  const markSwatch = () => {
    const v = color.value.toLowerCase();
    let preset = false;
    for (const b of swatches.querySelectorAll(".swatch[data-c]")) {
      const on = b.dataset.c === v;
      preset ||= on;
      b.classList.toggle("sel", on);
    }
    customSwatch.classList.toggle("sel", !preset);
    customSwatch.style.setProperty("--c", preset ? "" : v);
  };
  for (const [c, label] of ROLE_COLORS) {
    swatches.append(h("button.swatch", { type: "button", title: label, dataset: { c }, style: { background: c }, onclick: () => ((color.value = c), markSwatch()) }));
  }
  const customSwatch = h("label.swatch.swatch-custom", { title: "Свой цвет из палитры" }, color);
  swatches.append(customSwatch);
  color.oninput = markSwatch;
  markSwatch();
  S.newRolePerms = S.newRolePerms || ["ai"];
  const create = () => {
    if (!name.value.trim()) return;
    send("role-create", { name: name.value, text: color.value, keys: admin ? S.newRolePerms : [] });
    name.value = "";
  };
  name.onkeydown = (e) => {
    if (e.key === "Enter") create();
  };
  c.append(
    h("div", { style: { marginTop: "12px" } }, h("div.muted.small", { style: { marginBottom: "6px" } }, `Цвет новой ${item}`), swatches),
    h("div", { style: { display: "flex", gap: "8px", marginTop: "8px", maxWidth: "560px", alignItems: "center" } }, name, h("button.btn.btn-primary", { onclick: create }, admin ? "Создать роль" : "Создать метку"))
  );
  if (admin) c.append(h("div", { style: { marginTop: "8px" } }, h("span.muted.small", null, "Права новой роли"), permChips(S.newRolePerms, (p) => (S.newRolePerms = p))));
}

const ROLE_COLORS = [
  ["#22d3ee", "Бирюзовый"],
  ["#3b82f6", "Синий"],
  ["#8b5cf6", "Фиолетовый"],
  ["#ec4899", "Розовый"],
  ["#ef4444", "Красный"],
  ["#f97316", "Оранжевый"],
  ["#facc15", "Жёлтый"],
  ["#22c55e", "Зелёный"],
  ["#14b8a6", "Морская волна"],
  ["#a3a3a3", "Серый"],
];

// ---------- ключи доступа ----------

function inviteDead(inv) {
  return (inv.expiresAt && inv.expiresAt <= Date.now()) || (inv.maxUses > 0 && inv.people >= inv.maxUses);
}

function inviteSummary(inv) {
  if (inv.expiresAt && inv.expiresAt <= Date.now()) return "Срок истёк";
  if (inv.maxUses && inv.people >= inv.maxUses) return "Все места заняты · " + inv.people + " из " + inv.maxUses;
  const limit = inv.maxUses === 1 ? "На одного" : inv.maxUses ? "Вошли " + inv.people + " из " + inv.maxUses : "Многоразовое · вошли " + inv.people;
  return limit + (inv.expiresAt ? " · до " + fmtFull(inv.expiresAt) : " · бессрочно");
}

function inviteLink(code) {
  return `${location.origin}/#k=${code}`;
}

async function copyText(text, msg = "Ссылка скопирована — отправьте её другу.") {
  try {
    await navigator.clipboard.writeText(text);
  } catch {
    const focused = document.activeElement;
    const ta = h("textarea", { readonly: true, style: { position: "fixed", opacity: 0 } });
    ta.value = text;
    document.body.append(ta);
    let copied = false;
    try {
      ta.select();
      copied = document.execCommand("copy");
    } catch {
      // Браузер может заблокировать и резервный способ.
    } finally {
      ta.remove();
      focused?.focus({ preventScroll: true });
    }
    if (!copied) return toast("Не удалось скопировать текст.", "error");
  }
  toast(msg, "ok");
}

let inviteView = null;

function createInviteDialog(info) {
  const name = h("input.input", { maxlength: 40, placeholder: "Например, для команды" });
  const limit = select([["1", "Один человек"], ["custom", "Указать количество"], ["0", "Без ограничений"]], "1");
  const count = h("input.input", { type: "number", min: 2, max: 1000, required: true, value: "5", "aria-label": "Количество мест" });
  count.hidden = true;
  limit.onchange = () => {
    count.hidden = limit.value !== "custom";
    if (!count.hidden) count.select();
  };
  const ttl = select([["0", "Без срока"], ["3600", "1 час"], ["86400", "1 день"], ["604800", "7 дней"], ["2592000", "30 дней"]], "0");
  modal({
    title: "Новое приглашение",
    body: [
      h("label.field", null, h("span", null, "Название · необязательно"), name),
      h("label.field", null, h("span", null, "Количество участников"), limit, count),
      h("p.muted.small", null, "Повторный вход в тот же аккаунт не занимает ещё одно место."),
      h("label.field", null, h("span", null, "Срок действия"), ttl),
      !info.required ? h("p.info-box", null, "После создания первого приглашения новым участникам для входа понадобится ссылка.") : null,
    ],
    okText: "Создать приглашение",
    onOk: () => {
      if (limit.value === "custom" && !count.reportValidity()) return false;
      const maxUses = limit.value === "custom" ? +count.value : +limit.value;
      if (!send("invite-create", { name: name.value.trim(), maxUses, ttl: +ttl.value })) {
        toast("Нет связи с сервером.", "error");
        return false;
      }
      inviteView = null;
      const search = $(".invite-search", settingsEl);
      if (search) search.value = "";
      $(".settings-content-scroll", settingsEl).scrollTop = 0;
    },
  });
}

function inviteLinkField(title, link) {
  const input = h("input.input", { readonly: true, value: link, onclick: (event) => event.target.select() });
  return h("div.invite-link", null,
    h("label.field", null, h("span", null, title), input),
    h("button.btn.btn-sm", { onclick: () => copyText(link, "Ссылка скопирована.") }, "Копировать"));
}

function inviteRow(inv, view) {
  const dead = inviteDead(inv);
  const title = inv.label || "Приглашение · " + inv.code.slice(-6);
  const webLink = inviteLink(inv.code);
  const details = h("div.invite-details");
  const toggle = h("button.invite-heading", { type: "button" },
    h("span", { html: icon("chevron", 16) }),
    h("span.invite-text", null, h("strong", null, title), h("span.muted.small", null, inviteSummary(inv))));
  const row = h("div.invite-row", null, h("div.invite-line", null, toggle,
    dead ? null : h("button.btn.btn-sm", {
      "aria-label": "Копировать ссылку · " + title,
      onclick: () => {
        if (inviteDead(inv)) return view.draw();
        copyText(webLink, "Ссылка скопирована.");
      },
    }, "Копировать ссылку")), details);
  const expand = (open) => {
    toggle.setAttribute("aria-expanded", String(open));
    details.hidden = !open;
    details.replaceChildren();
    if (!open) return;
    const metadata = ["Создано " + fmtFull(inv.createdAt), inv.createdBy, "Входов: " + inv.uses];
    if (dead) metadata.push("Участников: " + inv.people);
    details.append(h("p.small.muted", null, metadata.filter(Boolean).join(" · ")));
    if (!inv.expiresAt || inv.expiresAt > Date.now()) {
      if (dead) details.append(h("p.small.muted", null, "Войти могут только те, кто уже использовал ссылку."));
      details.append(inviteLinkField("Для браузера", webLink));
      const desktop = S.desktopInvite && desktopInviteString(S.desktopInvite, inv.code);
      if (desktop) details.append(inviteLinkField("Для приложения на ПК", desktop));
      else if (S.desktopInvite) details.append(h("p.muted.small", null, "Для ссылки на ПК нужен сервер с HTTPS."));
    }
    details.append(h("button.btn.btn-sm.btn-danger", {
      onclick: () => modal({
        title: dead ? "Удалить из истории?" : "Отозвать приглашение?",
        body: h("p", null, dead ? "Удалить запись «" + title + "»?" : "Ссылка «" + title + "» перестанет работать для новых участников. У вошедших доступ сохранится."),
        okText: dead ? "Удалить" : "Отозвать",
        danger: true,
        onOk: () => send("invite-delete", { text: inv.code }),
      }),
    }, dead ? "Удалить из истории" : "Отозвать приглашение"));
  };
  expand(view.expanded.has(inv.code));
  toggle.onclick = () => {
    if (view.expanded.has(inv.code)) view.expanded.delete(inv.code);
    else view.expanded.add(inv.code);
    expand(view.expanded.has(inv.code));
  };
  return row;
}

function settingsAccess(c) {
  if (!S.invitesRequested) S.invitesRequested = send("invites");
  if (!S.desktopInviteRequested) S.desktopInviteRequested = send("desktop-invite");
  const info = S.invites;
  if (!info) {
    c.append(h("p.muted", null, "Загрузка…"));
    return;
  }
  const view = inviteView ??= { history: false, query: "", expanded: new Set(), limit: 12 };
  const status = info.master ? "Вход по приглашению или ключу сервера" : info.required ? "Вход по приглашению" : "Вход открыт";
  const create = h("button.btn.btn-primary", { onclick: () => createInviteDialog(info) }, "Создать приглашение");
  c.append(h("div.invite-toolbar", null, h("span.muted", null, status), create));
  if (!info.required && S.desktopInvite) {
    const link = desktopInviteString(S.desktopInvite, "");
    if (link) c.append(inviteLinkField("Для приложения на ПК", link));
  }
  if (!info.invites.length) {
    c.append(h("p.muted", null, "Приглашений пока нет."));
    return;
  }
  const search = h("input.input.invite-search", { type: "search", placeholder: "Поиск по названию или коду", "aria-label": "Поиск приглашений", value: view.query });
  const active = h("button.stats-tab");
  const archive = h("button.stats-tab");
  const list = h("div.invite-list");
  const tabs = h("div.stats-tabs", { role: "group", "aria-label": "Статус приглашений" }, active, archive);
  const clear = h("button.btn.btn-link", { onclick: () => modal({
    title: "Очистить историю приглашений?",
    body: h("p", null, "Скрыть все заполненные и просроченные приглашения из списка? Действующие ссылки и доступ участников сохранятся."),
    okText: "Очистить историю", danger: true,
    onOk: () => send("invite-archive"),
  }) }, "Очистить историю");
  c.append(h("div.invite-toolbar", null, tabs, search), clear, list);
  const invites = [...info.invites].reverse();
  const draw = () => {
    const query = view.query.trim().toLowerCase().split("#k=").pop();
    const matches = invites.filter((inv) => !query || (inv.label || "").toLowerCase().includes(query) || inv.code.includes(query));
    const current = matches.filter((inv) => !inviteDead(inv));
    const past = matches.filter(inviteDead);
    active.textContent = "Активные · " + current.length;
    archive.textContent = "История · " + past.length;
    for (const tab of [active, archive]) {
      const selected = (tab === archive) === view.history;
      tab.classList.toggle("sel", selected);
      tab.setAttribute("aria-pressed", String(selected));
    }
    clear.hidden = !view.history || !past.length || !!query;
    const rows = view.history ? past : current;
    list.replaceChildren(...rows.slice(0, view.limit).map((inv) => inviteRow(inv, view)));
    if (!rows.length) {
      const empty = view.history ? "Здесь появятся использованные и истёкшие приглашения." : "Активных приглашений нет.";
      list.append(h("p.muted", { role: "status" }, query ? "В этом списке ничего не найдено." : empty));
    }
    if (rows.length > view.limit) {
      list.append(h("button.btn", { onclick: () => {
        const firstNew = view.limit;
        view.limit += 12;
        draw();
        $$(".invite-heading", list)[firstNew]?.focus({ preventScroll: true });
      } }, "Показать ещё " + Math.min(12, rows.length - view.limit)));
    }
  };
  view.draw = draw;
  active.onclick = archive.onclick = (event) => {
    view.history = event.currentTarget === archive;
    view.limit = 12;
    draw();
  };
  search.oninput = () => {
    view.query = search.value;
    view.limit = 12;
    draw();
  };
  draw();
}

function settingsDonate(c) {
  c.append(
    h("h2", null, "Поддержать проект"),
    h("p.muted", null, "Отсканируйте QR-код в приложении банка."),
    h("img", { src: "/donate-qr.png", alt: "QR для доната", style: { width: "240px", borderRadius: "12px", background: "#fff", padding: "8px" } })
  );
}

// ---------- приложение для Windows ----------

const DESKTOP_REPO = "S1bbb/z228_voicechat_reimagined";
const DESKTOP_RELEASES = `https://github.com/${DESKTOP_REPO}/releases`;

// последний релиз десктопа на GitHub: {version, url, size}; null — не нашли
let desktopReleaseCache = null;
async function latestDesktopRelease() {
  if (desktopReleaseCache) return desktopReleaseCache;
  const r = await fetch(`https://api.github.com/repos/${DESKTOP_REPO}/releases?per_page=20`, { headers: { Accept: "application/vnd.github+json" } });
  if (!r.ok) throw new Error("GitHub ответил " + r.status);
  for (const rel of await r.json()) {
    if (rel.draft || rel.prerelease || !String(rel.tag_name).startsWith("desktop-v")) continue;
    const exe = (rel.assets || []).find((a) => /-setup\.exe$/i.test(a.name));
    if (exe) return (desktopReleaseCache = { version: rel.tag_name.replace(/^desktop-v/, ""), url: exe.browser_download_url, size: exe.size });
  }
  return null;
}

// строка-приглашение для приложения из данных сервера и своего ключа
function desktopInviteString(di, code) {
  let host = location.host;
  if (location.protocol !== "https:") {
    if (!di.httpsPort) return "";
    host = location.hostname + ":" + di.httpsPort;
  }
  const q = new URLSearchParams();
  if (di.spki) q.set("fp", di.spki);
  if (code) q.set("k", code);
  if (di.name) q.set("n", di.name);
  return `z228://${host}/?${q}`;
}

// ---------- статистика голосовых каналов ----------

function fmtDur(ms) {
  const m = Math.floor(ms / 60e3);
  if (m < 1) return Math.max(1, Math.round(ms / 1000)) + " с";
  const d = Math.floor(m / 1440);
  const hh = Math.floor((m % 1440) / 60);
  const mm = m % 60;
  if (d) return `${d} д ${hh} ч`;
  if (hh) return mm ? `${hh} ч ${mm} мин` : `${hh} ч`;
  return `${mm} мин`;
}

const nickRoleColor = (nick) => {
  const r = (S.roles || []).find((x) => x.id === (S.userRoles || {})[nick.toLowerCase()]);
  return r ? r.color : null;
};

const STATS_PERIODS = [
  ["day", "Сегодня"],
  ["week", "Неделя"],
  ["month", "Месяц"],
  ["all", "Всё время"],
];

function statsPeriodTTL(p) {
  if (p === "day") {
    const d = new Date();
    d.setHours(0, 0, 0, 0);
    return Math.max(60, Math.ceil((Date.now() - d.getTime()) / 1000));
  }
  return { week: 7 * 86400, month: 30 * 86400 }[p] || 0;
}

function settingsStats(c) {
  let period = lsGet("z228.statsPeriod", "week");
  if (!STATS_PERIODS.some(([id]) => id === period)) period = "week";
  const tabs = h("div.stats-tabs");
  const body = h("div.stats-body", null, h("p.muted", null, "Загрузка статистики…"));
  let requestedTTL;
  const ask = () => {
    requestedTTL = statsPeriodTTL(period);
    send("voice-stats", { ttl: requestedTTL });
  };
  const drawTabs = () => {
    tabs.innerHTML = "";
    for (const [id, label] of STATS_PERIODS)
      tabs.append(
        h(
          "button.stats-tab" + (id === period ? ".sel" : ""),
          {
            onclick: () => {
              period = id;
              lsSet("z228.statsPeriod", id);
              drawTabs();
              ask();
            },
          },
          label
        )
      );
  };
  drawTabs();
  S.onVoiceStats = (m) => {
    if (m.ttl === requestedTTL) drawStats(body, m.stats);
  };
  c.append(tabs, body);
  ask();
}

function drawStats(body, st) {
  body.innerHTML = "";
  if (!st?.users?.length) {
    body.append(h("div.stats-empty", null, h("p", null, "За этот период звонков не было.")));
    return;
  }
  const top = st.users[0].ms || 1;
  const medals = ["🥇", "🥈", "🥉"];
  body.append(
    h(
      "div.stats-summary",
      null,
      h("div", null, h("b", null, fmtDur(st.totalMs)), h("span", null, "всего в голосовых")),
      h("div", null, h("b", null, String(st.users.length)), h("span", null, "человек")),
      h("div", null, h("b", null, st.channels[0] ? st.channels[0].name : "—"), h("span", null, "самый активный канал"))
    ),
    h("h3.stats-h", null, "Люди")
  );
  const list = h("div.stats-list");
  st.users.forEach((u, i) => {
    const color = nickRoleColor(u.nickname);
    const chans = u.channels.map((c) => `${c.name} ${fmtDur(c.ms)}`).join(" · ");
    list.append(
      h(
        "div.stats-row",
        { title: `Заходов: ${u.sessions} · самый долгий раз: ${fmtDur(u.longest)}` },
        h("span.stats-rank", null, medals[i] || String(i + 1)),
        avatar(u.nickname, 32),
        h(
          "div.stats-main",
          null,
          h("div.stats-line", null, h("span.stats-nick", color ? { style: { color } } : null, u.nickname), h("span.stats-time", null, fmtDur(u.ms))),
          h("div.stats-bar", null, h("i", { style: { width: Math.max(2, (u.ms / top) * 100) + "%", background: color || "" } })),
          h("div.stats-sub", null, chans + ` · заходов: ${u.sessions}`)
        )
      )
    );
  });
  body.append(list);

  if (st.channels.length > 1) {
    const ctop = st.channels[0].ms || 1;
    const cl = h("div.stats-list");
    for (const c of st.channels)
      cl.append(
        h(
          "div.stats-row.stats-row-ch",
          null,
          h("span.stats-rank", { html: icon("speaker", 18) }),
          h(
            "div.stats-main",
            null,
            h("div.stats-line", null, h("span.stats-nick", null, c.name), h("span.stats-time", null, fmtDur(c.ms))),
            h("div.stats-bar", null, h("i", { style: { width: Math.max(2, (c.ms / ctop) * 100) + "%" } })),
            h("div.stats-sub", null, `людей: ${c.people}`)
          )
        )
      );
    body.append(h("h3.stats-h", null, "Каналы"), cl);
  }
}

function desktopAppDialog() {
  const status = h("p.muted.small", { style: { margin: "8px 0 0" } }, "Ищу последнюю версию…");
  const dl = h("a.btn.btn-primary", { href: `${DESKTOP_RELEASES}/latest`, target: "_blank", rel: "noopener", style: { display: "inline-flex", alignItems: "center", gap: "8px", textDecoration: "none" } });
  dl.innerHTML = icon("download", 18);
  dl.append("Скачать для Windows");
  latestDesktopRelease()
    .then((rel) => {
      if (!rel) {
        status.textContent = "Готовой сборки пока нет — откроется страница релизов.";
        return;
      }
      dl.href = rel.url;
      dl.removeAttribute("target");
      status.textContent = `Версия ${rel.version} · ${fmtSize(rel.size)} · Windows 10/11`;
    })
    .catch(() => (status.textContent = "Не удалось спросить GitHub — откроется страница релизов."));

  const body = [
    h(
      "p",
      { style: { marginTop: 0 } },
      "Приложение ZALUPA228: рация, мьют и оглушение на клавишах, которые работают поверх игр (и на боковых кнопках мыши), значок в трее, автообновление."
    ),
    h("div", null, dl, status),
  ];

  // строка для первого входа: свой ключ уже есть в браузере — не надо просить у админа
  const inviteBox = h("div", { style: { marginTop: "16px" } });
  body.push(inviteBox);
  const fillInvite = (di) => {
    inviteBox.innerHTML = "";
    const str = desktopInviteString(di, S.password);
    if (!str) return;
    const inp = h("input.input", { readonly: true, value: str, style: { flex: "1", height: "32px", fontSize: "13px" }, onclick: (e) => e.target.select() });
    inviteBox.append(
      h("div.small", { style: { fontWeight: 600, marginBottom: "6px" } }, "Строка для входа в приложение"),
      h("div", { style: { display: "flex", gap: "8px" } }, inp, h("button.btn.btn-sm", { onclick: () => copyText(str, "Строка скопирована — вставьте её в приложение.") }, "Копировать")),
      h("p.muted.small", { style: { margin: "6px 0 0" } }, "Приложение спросит её при первом запуске. В ней адрес сервера, отпечаток его сертификата и ваш ключ — никому не пересылайте.")
    );
  };
  if (S.ready) {
    if (S.desktopInvite) fillInvite(S.desktopInvite);
    S.onDesktopInvite = fillInvite;
    send("desktop-invite");
  }
  body.push(
    h(
      "p.muted.small",
      { style: { marginBottom: 0, marginTop: "16px" } },
      "Windows может показать «Windows защитила ваш компьютер» — нажмите «Подробнее» → «Выполнить в любом случае»: установщик не подписан платным сертификатом."
    )
  );
  modal({ title: "Приложение для Windows", body, okText: "Готово", cancelText: null, onOk: () => (S.onDesktopInvite = null) });
}

function clearAccountSession() {
  S.accountToken = "";
  lsSet("z228.accountToken", "");
  $("#loginAccountPassword").value = "";
}

function logout() {
  leaveVoice();
  if (S.accountToken) send("account-logout");
  clearAccountSession();
  closeSettings();
  disconnect();
  S.nick = "";
  lsSet("z228.nick", "");
  lsSet("z228.adminToken", "");
  S.adminToken = "";
  showLogin();
}

function applyTheme() {
  document.documentElement.dataset.theme = S.settings.theme === "light" ? "light" : "dark";
  const d = S.settings.design;
  document.documentElement.dataset.design = DESIGNS.some(([id]) => id === d) ? d : DEFAULT_SETTINGS.design;
  if (!PALETTES.some(([id]) => id === S.settings.palette)) {
    S.settings.palette = DEFAULT_SETTINGS.palette;
    saveSettings();
  }
  document.documentElement.dataset.palette = S.settings.palette;
  const chromeColor = isIPhone ? "--bg-primary" : "--bg-tertiary";
  $('meta[name="theme-color"]').content = getComputedStyle(document.documentElement).getPropertyValue(chromeColor).trim();
}

// ============================================================ вход

const isIPhone = !isDesktop && /iPhone|iPod/.test(navigator.userAgent);
const isHomeScreen = () => navigator.standalone || matchMedia("(display-mode: standalone)").matches;
const mobileLayout = matchMedia("(max-width: 760px), (max-width: 1000px) and (hover: none) and (orientation: landscape)");
const wideMembersLayout = matchMedia("(min-width: 1101px)");

function showIPhoneInstall() {
  modal({
    title: "Добавить на экран «Домой»",
    body: h("ol.install-steps", null,
      h("li", null, "Откройте чат в Safari и нажмите «Поделиться»."),
      h("li", null, "Выберите «На экран “Домой”»."),
      h("li", null, "Включите «Открыть как веб-приложение», если есть такой переключатель, и нажмите «Добавить».")
    ),
    okText: "Понятно",
    cancelText: null,
  });
}

if (isIPhone) document.documentElement.classList.add("is-iphone");
if (window.visualViewport) {
  const viewport = window.visualViewport;
  const portrait = matchMedia("(orientation: portrait)");
  const syncMobileViewport = () => {
    const root = document.documentElement;
    const height = window.innerHeight;
    const visualBottom = viewport.height + Math.max(viewport.offsetTop, 0);
    const overlap = Math.max(0, Math.round(height - visualBottom));
    const editable = document.activeElement?.matches("textarea, input, [contenteditable='true']");
    const keyboardOpen = mobileLayout.matches && editable && viewport.scale === 1 && height - viewport.height > 100;
    const keepBottom = mobileLayout.matches && S.ready && S.view === "text" && isAtBottom(2);
    root.classList.toggle("keyboard-open", Boolean(keyboardOpen));
    if (keyboardOpen) {
      root.style.setProperty("--app-height", `${Math.round(Math.min(height, visualBottom))}px`);
      root.style.setProperty("--keyboard-inset", `${overlap}px`);
    } else {
      root.style.removeProperty("--app-height");
      root.style.removeProperty("--keyboard-inset");
    }

    if (isIPhone && isHomeScreen() && portrait.matches && viewport.scale === 1 &&
        Math.abs(viewport.height - height) <= 3 && Math.abs(viewport.offsetTop) <= 1) {
      const style = getComputedStyle(root);
      const top = parseFloat(style.getPropertyValue("--iphone-safe-top"));
      const bottom = parseFloat(style.getPropertyValue("--iphone-safe-bottom"));
      const lostHeight = screen.height - height;
      // Some iPhone Home Screen apps lose one status-bar height below the viewport (WebKit bug 313800).
      root.classList.toggle("iphone-bottom-outside",
        bottom > 0 && top > bottom && lostHeight >= bottom && Math.abs(lostHeight - top) <= 3);
    }
    if (keepBottom) scrollToBottom();
  };
  viewport.addEventListener("resize", syncMobileViewport);
  viewport.addEventListener("scroll", syncMobileViewport);
  window.addEventListener("resize", syncMobileViewport);
  window.addEventListener("pageshow", syncMobileViewport);
  portrait.addEventListener("change", () => {
    document.documentElement.classList.remove("iphone-bottom-outside");
    syncMobileViewport();
  });
  document.addEventListener("focusin", syncMobileViewport);
  document.addEventListener("focusout", () => requestAnimationFrame(syncMobileViewport));
  syncMobileViewport();
}
$("#loginInstall").onclick = showIPhoneInstall;

function showLoginKey(show) {
  $("#loginPasswordField").hidden = !show;
  if (!show) keyInput.required = false;
  $("#loginKeyToggle").hidden = show || S.loginStep === "nick";
  $("#loginKeyToggle").textContent = S.password ? "Изменить ключ сервера" : "Ввести ключ сервера";
  $("#loginKeyToggle").setAttribute("aria-expanded", String(show));
}
$("#loginKeyToggle").onclick = () => {
  showLoginKey(true);
  $("#loginPassword").focus();
};

function serverKey(value) {
  const raw = value.trim();
  if (!/^(?:https?:\/\/|z228:\/\/|#k=)/i.test(raw)) return raw;
  try {
    const url = new URL(raw, location.href);
    const params = url.protocol === "z228:" ? url.searchParams : new URLSearchParams(url.hash.slice(1));
    return params.get("k")?.trim() || "";
  } catch {
    return "";
  }
}

const keyInput = $("#loginPassword");
const revealKey = $("#loginKeyReveal");
function showServerKey(visible) {
  keyInput.type = visible ? "text" : "password";
  revealKey.setAttribute("aria-pressed", String(visible));
  revealKey.setAttribute("aria-label", visible ? "Скрыть ключ" : "Показать ключ");
}
revealKey.innerHTML = icon("eye", 20);
revealKey.onclick = () => showServerKey(keyInput.type === "password");
keyInput.oninput = () => {
  $("#loginError").hidden = true;
  keyInput.removeAttribute("aria-invalid");
};

const revealPassword = $("#loginReveal");
revealPassword.innerHTML = icon("eye", 20);
function showAccountPassword(visible) {
  $("#loginAccountPassword").type = visible ? "text" : "password";
  revealPassword.setAttribute("aria-pressed", String(visible));
  revealPassword.title = visible ? "Скрыть пароль" : "Показать пароль";
}
revealPassword.onclick = () => showAccountPassword($("#loginAccountPassword").type === "password");

function renderLoginMode() {
  showAccountPassword(false);
  const step = S.loginStep;
  const creating = step === "setup" || step === "register";
  const locked = step === "setup" || step === "password";
  const password = $("#loginAccountPassword");
  $("#loginNick").readOnly = locked;
  password.disabled = step === "nick";
  $("#loginAccountField").hidden = password.disabled;
  password.required = !password.disabled;
  password.autocomplete = creating ? "new-password" : "current-password";
  $("#loginPasswordLabel").textContent = creating ? "Новый пароль · от 4 символов" : "Пароль";
  $("#loginTitle").textContent = {
    nick: "Вход", register: "Регистрация", setup: "Теперь пароль обязателен", password: "Введите пароль",
  }[step];
  $("#loginSubtitle").textContent = step === "setup"
    ? "Раньше вы входили без пароля. Придумайте его, чтобы войти в свой аккаунт."
    : step === "nick" && S.password ? "Уже входили по этой ссылке? Введите прежний ник. Если вы здесь впервые, зарегистрируйтесь." : "";
  $("#loginBtn").textContent = {
    nick: "Продолжить", register: "Создать аккаунт", setup: "Сохранить и войти", password: "Войти",
  }[step];
  $("#loginMode").textContent = locked ? "Сменить ник" : creating ? "Уже есть аккаунт? Войти" : "Зарегистрироваться";
  $("#loginBtn").disabled = false;
}

$("#loginMode").onclick = () => {
  disconnect();
  S.loginStep = S.loginStep === "nick" ? "register" : "nick";
  $("#loginAccountPassword").value = "";
  $("#loginError").hidden = true;
  if (!$("#loginPasswordField").hidden) S.password = serverKey(keyInput.value);
  showServerKey(false);
  showLoginKey(false);
  renderLoginMode();
  $("#loginNick").focus();
  $("#loginNick").select();
};

function showLogin(error, needPassword, needAccountPassword) {
  resetComposer();
  if (settingsEl) closeSettings();
  closeServerMenu();
  lastPersonalSection = "voice";
  lastServerSection = "";
  $("#app").hidden = true;
  $("#login").hidden = false;
  banner(null);
  $("#loginNick").value = S.nick || "";
  showLoginKey(!!needPassword);
  renderLoginMode();
  showServerKey(false);
  keyInput.value = S.password || "";
  keyInput.required = !!needPassword;
  keyInput.setAttribute("aria-invalid", String(!!needPassword && !!error));
  const err = $("#loginError");
  err.hidden = !error;
  err.textContent = error || "";
  $("#loginHint").textContent = window.isSecureContext ? "" : "Чтобы пользоваться микрофоном, откройте чат по HTTPS.";
  $("#loginApp").hidden = isDesktop || isIPhone;
  $("#loginInstall").hidden = !isIPhone || isHomeScreen();
  const focusPassword = needAccountPassword && !$("#loginAccountPassword").disabled;
  const field = focusPassword ? "#loginAccountPassword" : needPassword ? "#loginPassword" : "#loginNick";
  if (!isIPhone) setTimeout(() => {
    $(field).focus();
    if (field === "#loginPassword") keyInput.select();
  });
}

$("#loginForm").addEventListener("submit", (e) => {
  e.preventDefault();
  const nick = $("#loginNick").value.trim();
  if (!nick) return;
  const password = $("#loginAccountPassword");
  if (S.loginStep === "register" || S.loginStep === "setup") {
    const value = password.value;
    const tooLong = new TextEncoder().encode(value).length > 256;
    if (!value.trim() || Array.from(value).length < 4 || tooLong) {
      const error = $("#loginError");
      error.textContent = tooLong ? "Пароль слишком длинный. Максимум 256 байт." : "Придумайте пароль из 4 или более символов.";
      error.hidden = false;
      password.focus();
      return;
    }
  }
  S.nick = nick;
  if (!$("#loginPasswordField").hidden) {
    const key = serverKey(keyInput.value);
    if (!key && (keyInput.value.trim() || keyInput.required)) {
      const error = $("#loginError");
      error.textContent = keyInput.value.trim() ? "В ссылке нет ключа. Вставьте приглашение целиком или введите код." : "Введите ключ сервера или вставьте приглашение.";
      error.hidden = false;
      keyInput.focus();
      return;
    }
    S.password = key;
    keyInput.value = key;
  }
  $("#loginError").hidden = true;
  $("#loginBtn").disabled = true;
  setTimeout(() => ($("#loginBtn").disabled = false), 1500);
  disconnect();
  connect();
});

// ============================================================ уведомления-тосты, баннер

function toast(text, kind = "") {
  // одинаковое сообщение не дублируем — просто продлеваем уже показанное
  const same = $$(".toast").find((t) => t.textContent === text);
  if (same) {
    same.remove();
  }
  const el = h("div.toast" + (kind ? "." + kind : ""), null, text);
  $("#toasts").append(el);
  setTimeout(() => el.remove(), kind === "error" ? 6000 : 3500);
}

function banner(text, warn) {
  const b = $("#connBanner");
  b.hidden = !text;
  b.textContent = text || "";
  b.classList.toggle("error", !warn);
}

// ============================================================ мобильная раскладка

function closeMobileSidebar() {
  if ($("#app").classList.contains("show-sidebar")) setMobileDrawer("");
}

function setMobileDrawer(drawer) {
  closeServerMenu();
  $("#app").classList.toggle("show-sidebar", drawer === "sidebar");
  $("#app").classList.toggle("show-members", drawer === "members");
  $("#mobileMenuBtn").setAttribute("aria-expanded", String(drawer === "sidebar"));
  syncMembersPanel();
  $("#drawerBackdrop").hidden = !drawer;
}

function closeServerMenu(restoreFocus = false) {
  const menu = $("#serverMenu");
  if (menu.hidden) return;
  menu.hidden = true;
  $("#serverHeader").setAttribute("aria-expanded", "false");
  if (restoreFocus) $("#serverHeader").focus({ preventScroll: true });
}

function syncMembersPanel() {
  const app = $("#app");
  const open = wideMembersLayout.matches ? !app.classList.contains("hide-members") : app.classList.contains("show-members");
  app.classList.toggle("members-open", open);
  $("#members").inert = !open;
  $("#membersToggle").setAttribute("aria-expanded", String(open));
}

function setMobileSearch(open) {
  $("#headerSearch").classList.toggle("mobile-search-open", open);
  $("#mobileSearchBtn").setAttribute("aria-expanded", String(open));
  if (open) $("#searchInput").focus();
  else $("#searchInput").blur();
}

// ============================================================ ширина панелей

const PANEL_LIMITS = { sidebar: [200, 440, 240], members: [180, 420, 240] };

function applyPanelWidths() {
  const w = lsGet("z228.panels", {});
  for (const [name, [min, max]] of Object.entries(PANEL_LIMITS)) {
    if (w[name]) document.documentElement.style.setProperty(`--${name}-w`, Math.min(max, Math.max(min, w[name])) + "px");
    else document.documentElement.style.removeProperty(`--${name}-w`);
  }
}

function bindResizer(handle, name, panel, fromRight) {
  const [min, max] = PANEL_LIMITS[name];
  handle.addEventListener("pointerdown", (e) => {
    if (e.button !== 0) return;
    e.preventDefault();
    const startX = e.clientX;
    const startW = panel.getBoundingClientRect().width;
    handle.setPointerCapture(e.pointerId);
    handle.classList.add("dragging");
    document.body.classList.add("resizing");
    let width = startW;
    const move = (ev) => {
      const dx = ev.clientX - startX;
      width = Math.round(Math.min(max, Math.max(min, startW + (fromRight ? -dx : dx))));
      document.documentElement.style.setProperty(`--${name}-w`, width + "px");
    };
    const up = () => {
      handle.removeEventListener("pointermove", move);
      handle.removeEventListener("pointerup", up);
      handle.removeEventListener("pointercancel", up);
      handle.classList.remove("dragging");
      document.body.classList.remove("resizing");
      const w = lsGet("z228.panels", {});
      w[name] = width;
      lsSet("z228.panels", w);
    };
    handle.addEventListener("pointermove", move);
    handle.addEventListener("pointerup", up);
    handle.addEventListener("pointercancel", up);
  });
  handle.addEventListener("dblclick", () => {
    const w = lsGet("z228.panels", {});
    delete w[name];
    lsSet("z228.panels", w);
    applyPanelWidths();
  });
}

// ============================================================ события

function bindUi() {
  applyPanelWidths();
  new ResizeObserver(() => layoutStage()).observe($("#stageGrid"));
  bindResizer($("#sidebarResizer"), "sidebar", $("#sidebar"), false);
  bindResizer($("#membersResizer"), "members", $("#members"), true);
  syncMembersPanel();
  wideMembersLayout.addEventListener("change", () => setMobileDrawer(""));

  for (const el of $$("[data-icon]")) el.innerHTML = icon(el.dataset.icon, el.classList.contains("round-btn") ? 24 : 20);

  $("#micBtn").onclick = toggleMute;
  $("#deafBtn").onclick = toggleDeafen;
  $("#stMic").onclick = toggleMute;
  $("#stDeaf").onclick = toggleDeafen;
  $("#settingsBtn").onclick = () => openSettings();
  $("#vpLeave").onclick = leaveVoice;
  $("#stLeave").onclick = leaveVoice;
  $("#vpScreen").onclick = toggleScreen;
  $("#vpCamera").onclick = toggleCamera;
  $("#stCamera").onclick = toggleCamera;
  $("#stScreen").onclick = toggleScreen;
  $("#voiceChannelLink").onclick = () => voice.channelId && openStage(voice.channelId);
  $("#meBtn").onclick = (e) => userMenu(e, userById(S.me.id) || { id: S.me.id, nickname: S.me.nickname });
  $("#meBtn").oncontextmenu = (e) => audioMenu(e);
  $("#micBtn").oncontextmenu = (e) => audioMenu(e, "in");
  $("#deafBtn").oncontextmenu = (e) => audioMenu(e, "out");
  $("#pinsBtn").onclick = (e) => {
    e.stopPropagation();
    openPins(e.currentTarget);
  };
  $("#sendBtn").onclick = submitComposer;
  $("#mobileSearchBtn").onclick = () => setMobileSearch(true);
  $("#mobileSearchClose").onclick = () => setMobileSearch(false);
  $("#headerSearch").onsubmit = (e) => {
    e.preventDefault();
    const input = $("#searchInput");
    if (!input.value.trim()) {
      input.focus();
      return;
    }
    openSearch(input.value);
    if (mobileLayout.matches) setMobileSearch(false);
  };
  $("#searchClear").onclick = () => {
    const input = $("#searchInput");
    input.value = "";
    closeSearch();
    input.focus();
  };
  $("#searchInput").addEventListener("keydown", (e) => {
    if (e.key === "Escape") {
      e.currentTarget.value = "";
      closeSearch();
      e.currentTarget.blur();
      if (mobileLayout.matches) setMobileSearch(false);
    }
  });
  $("#searchInput").addEventListener("search", (e) => {
    if (!e.currentTarget.value) closeSearch();
  });
  $("#membersToggle").onclick = () => {
    const app = $("#app");
    if (mobileLayout.matches) setMobileDrawer(app.classList.contains("show-members") ? "" : "members");
    else {
      app.classList.toggle(wideMembersLayout.matches ? "hide-members" : "show-members");
      syncMembersPanel();
    }
  };
  $("#mobileMenuBtn").onclick = () => setMobileDrawer($("#app").classList.contains("show-sidebar") ? "" : "sidebar");
  $("#closeChannels").onclick = (event) => {
    event.stopPropagation();
    setMobileDrawer("");
  };
  $("#drawerBackdrop").onclick = () => setMobileDrawer("");
  mobileLayout.addEventListener("change", () => {
    setMobileDrawer("");
    setMobileSearch(false);
  });

  const serverHeader = $("#serverHeader");
  const serverMenu = $("#serverMenu");
  serverMenu.addEventListener("click", (event) => {
    if (event.target.closest("button")) closeServerMenu(true);
  }, true);
  serverHeader.onkeydown = (event) => {
    if (event.target !== serverHeader || !["Enter", " ", "ArrowDown"].includes(event.key)) return;
    event.preventDefault();
    if (serverMenu.hidden) serverHeader.click();
    $("button", serverMenu)?.focus();
  };
  serverMenu.onkeydown = (event) => {
    if (!["ArrowDown", "ArrowUp", "Home", "End"].includes(event.key)) return;
    event.preventDefault();
    const items = $$("button", serverMenu);
    const offset = event.key === "ArrowDown" ? 1 : -1;
    const next = (items.indexOf(document.activeElement) + offset + items.length) % items.length;
    items[event.key === "Home" ? 0 : event.key === "End" ? items.length - 1 : next].focus();
  };
  serverHeader.onclick = (e) => {
    e.stopPropagation();
    if (!serverMenu.hidden) return closeServerMenu();
    closeLayer();
    serverMenu.replaceChildren(
      menuItem("Year Recap 2026", () => send("year-recap"), { iconName: "chart" }),
      menuItem("Личные настройки", () => openSettings(), { iconName: "gear" }),
      menuItem(canManage() ? "Настройки сервера" : "Войти как админ", () => openSettings(canManage() ? "server" : "admin"), { iconName: "crown" }),
      ...(S.installPrompt
        ? [
            menuItem("Установить приложение", async () => {
              const p = S.installPrompt;
              S.installPrompt = null;
              p.prompt();
              await p.userChoice.catch(() => {});
            }, { iconName: "download" }),
          ]
        : []),
      ...(isIPhone && !isHomeScreen() ? [menuItem("Добавить на экран «Домой»", showIPhoneInstall, { iconName: "download" })] : []),
      ...(isDesktop || isIPhone ? [] : [menuItem("Приложение для Windows", desktopAppDialog, { iconName: "download" })]),
      h("div.menu-sep"),
      menuItem("Выйти из аккаунта", () => confirmSettingsExit(), { danger: true, iconName: "logout" })
    );
    serverMenu.style.top = serverHeader.offsetTop + serverHeader.offsetHeight + 6 + "px";
    serverMenu.hidden = false;
    serverHeader.setAttribute("aria-expanded", "true");
  };

  document.addEventListener("click", (e) => {
    const code = e.target.closest(".md-copy")?.nextElementSibling?.firstElementChild;
    if (code) copyText(code.textContent, "Код скопирован.");
    e.target.closest(".md-spoiler")?.classList.add("shown");
    if (!e.target.closest(".popover") && !(layerAnchor && layerAnchor.contains(e.target))) closeLayer();
    if (!e.target.closest("#serverMenu")) closeServerMenu();
  });

  document.addEventListener("keydown", (e) => {
    if ($(".settings-confirm[open]")) return;
    if (e.key === "Escape") {
      if (!serverMenu.hidden) return closeServerMenu(true);
      if (settingsEl && !document.querySelector(".modal-backdrop") && !$("#layer").children.length) {
        const search = $(".settings-nav input[type=search]", settingsEl);
        if (search.value) {
          e.preventDefault();
          search.value = "";
          search.dispatchEvent(new Event("input"));
          search.focus();
        } else if (mobileLayout.matches && !settingsIndex) $(".settings-back", settingsEl).click();
        else closeSettings();
        return;
      }
      if (!$("#lightbox").hidden) return closeLightbox();
      if ($("#layer").children.length) return closeLayer();
      if (document.querySelector(".modal-backdrop")) return;
      if (!$("#drawerBackdrop").hidden) return setMobileDrawer("");
      if ($("#searchPanel")) closeSearch();
    }
    // в приложении с назначенной глобальной клавишей мьют/оглушение переключает приложение — иначе сработает дважды
    if (e.ctrlKey && e.shiftKey && e.code === "KeyM" && !desktopBinding("mute")) {
      e.preventDefault();
      toggleMute();
    }
    if (e.ctrlKey && e.shiftKey && e.code === "KeyD" && !desktopBinding("deafen")) {
      e.preventDefault();
      toggleDeafen();
    }
    if (e.altKey && (e.key === "ArrowUp" || e.key === "ArrowDown")) {
      const list = textChannels();
      const i = list.findIndex((c) => c.id === S.textId);
      const next = list[(i + (e.key === "ArrowDown" ? 1 : list.length - 1)) % list.length];
      if (next) {
        e.preventDefault();
        selectText(next.id);
      }
    }
    // push-to-talk (в приложении рацию ведут глобальные клавиши — веб-обработчики молчат)
    if (desktopPtt()) return;
    if (S.settings.pushToTalk && S.settings.pttKey && e.code === S.settings.pttKey && !e.repeat) voice.setPttHeld(true);
  });
  document.addEventListener("keyup", (e) => {
    if (desktopPtt()) return;
    if (S.settings.pushToTalk && e.code === S.settings.pttKey) voice.setPttHeld(false);
  });
  // в игре окно чата всегда без фокуса: десктопную рацию по blur не сбрасываем
  window.addEventListener("blur", () => desktopPtt() || voice.setPttHeld(false));

  document.addEventListener("visibilitychange", () => {
    updateVideoSubscriptions();
    if (!document.hidden && S.view === "text" && isAtBottom(40)) markRead(S.textId);
  });

  // подсказки (реакции)
  let tip = null;
  document.addEventListener("mouseover", (e) => {
    const t = e.target.closest("[data-tip]");
    if (tip) {
      tip.remove();
      tip = null;
    }
    if (!t) return;
    tip = h("div.tooltip", null, t.dataset.tip);
    document.body.append(tip);
    const r = t.getBoundingClientRect();
    tip.style.left = Math.max(8, Math.min(r.left + r.width / 2 - tip.offsetWidth / 2, innerWidth - tip.offsetWidth - 8)) + "px";
    tip.style.top = r.top - tip.offsetHeight - 8 + "px";
  });

  // пинг для индикатора в голосовой панели
  setInterval(() => {
    if (voice.active && S.ready) send("ping", { t: performance.now() });
  }, 5000);

  // качество связи: снимаем статистику WebRTC и сообщаем серверу, чтобы видели другие
  setInterval(async () => {
    if (!voice.active || !S.ready || !S.me) return;
    const st = await voice.collectStats().catch(() => null);
    if (!st) return;
    S.myStats = st;
    const loss = Math.max(st.downLoss || 0, st.upLoss || 0);
    if (st.rtt != null) {
      S.quality[S.me.id] = { rtt: st.rtt, loss, jitter: st.jitter || 0 };
      send("voice-quality", { rtt: st.rtt, loss, jitter: st.jitter || 0 });
    }
    renderVoicePanel();
    updateQualityEls(S.me.id);
    if (qualityPopoverOpen()) showQualityDetails();
  }, 3000);
  $("#voiceStatus").onclick = (e) => {
    e.stopPropagation();
    showQualityDetails(e.currentTarget);
  };

  // браузеры не дают проигрывать звук до первого клика — разблокируем
  const unlockAll = () => {
    unlockSfx();
    voice.unlockAudio();
  };
  document.addEventListener("keydown", unlockSfx, { once: true });
  document.addEventListener("pointerdown", () => {
    unlockAll();
    if ($("#connBanner").textContent.includes("включить звук")) banner(null);
  });

  let resumeAfterPageShow = false;
  window.addEventListener("pagehide", (e) => {
    resumeAfterPageShow = e.persisted && S.wsWanted;
    S.rejoinVoiceId = 0;
    if (voice.active) voice.leave(true);
    disconnect();
  });
  window.addEventListener("pageshow", () => {
    if (resumeAfterPageShow) {
      resumeAfterPageShow = false;
      connect();
    }
  });

  bindComposer();
}

// ============================================================ старт

// ключ из ссылки-приглашения вида https://сервер/#k=КЛЮЧ — запоминаем и убираем из адресной строки
function readInviteFromUrl() {
  const key = new URLSearchParams(location.hash.slice(1)).get("k");
  if (!key || !/^[A-Za-z0-9_-]{4,128}$/.test(key)) return false;
  S.password = key;
  history.replaceState(null, "", location.pathname + location.search);
  return true;
}
readInviteFromUrl();
// ссылку вставили в уже открытую вкладку — страница не перезагружается, меняется только #
window.addEventListener("hashchange", () => {
  if (S.ready || !readInviteFromUrl()) return;
  renderLoginMode();
  showLoginKey(false);
  keyInput.value = S.password;
  $("#loginError").hidden = true;
  if (S.nick && S.loginStep !== "nick") {
    disconnect();
    connect();
  }
});

// браузер предлагает установить чат как приложение — перехватываем и показываем пункт в меню сервера
window.addEventListener("beforeinstallprompt", (e) => {
  e.preventDefault();
  S.installPrompt = e;
});

$("#loginApp").onclick = (e) => {
  e.preventDefault();
  desktopAppDialog();
};

bindUi();
applyTheme();
initDesktop({ S, voice, toggleMute, toggleDeafen, leaveVoice, sfx, saveSettings, toast });
if (S.nick) {
  connect();
} else {
  showLogin();
}
