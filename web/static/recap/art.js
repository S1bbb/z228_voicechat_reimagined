const mint = "#2fd4ee",
  lav = "#7953c9",
  sun = "#ebbe71",
  pink = "#ea91ad",
  ink = "#161a20";
const svg = (body, view = "0 0 520 420") =>
  '<svg aria-hidden="true" xmlns="http://www.w3.org/2000/svg" viewBox="' +
  view +
  '" fill="none" stroke="' +
  ink +
  '" stroke-width="5" stroke-linecap="round" stroke-linejoin="round">' +
  body +
  "</svg>";
const place = (body, x, y, s = 1, r = 0) =>
  '<g transform="translate(' + x + " " + y + ") rotate(" + r + ") scale(" + s + ')">' + body + "</g>";
const wave = (x, y, c, s = 1, r = 0) =>
  place(
    [12, 38, 72, 48, 20]
      .map((h, i) => '<path d="M' + i * 14 + " " + -h / 2 + "v" + h + '" stroke="' + c + '" stroke-width="8"/>')
      .join(""),
    x,
    y,
    s * 0.76,
    r,
  );
function bud(c = mint, ear = lav, mood = 0) {
  const eyes = [
    '<ellipse cx="-33" cy="-12" rx="8" ry="15"/><ellipse cx="28" cy="-12" rx="8" ry="15"/>',
    '<path d="M-46 -7q12 -23 24 0M15 -7q12 -23 24 0" fill="none" stroke-width="8"/>',
    '<path d="M-48 -12q12 19 24 0M13 -12q12 19 24 0" fill="none" stroke-width="8"/>',
  ][mood];
  return (
    '<path d="M-100 -15C-101 -144 99 -145 100 -15V66Q99 119 62 91Q45 73 26 94Q1 118 -26 94Q-44 75 -65 93Q-100 117 -100 67Z" fill="' +
    c +
    '"/>' +
    '<path d="M-89 27v45q0 26 24 7q24 -19 47 5q17 16 35 0q25 -25 51 -4q24 19 23 -10V28" stroke="none" fill="' +
    ink +
    '" opacity=".13"/>' +
    '<path d="M-73 -42q9 -22 31 -29" stroke="#fff" opacity=".42" stroke-width="8"/>' +
    '<g fill="' +
    ink +
    '">' +
    eyes +
    (mood === 2
      ? '<path d="M-12 17q10 8 20 0"/>'
      : '<path d="M-19 10q16 8 33 0q-1 26 -17 26t-16 -26Z"/><path d="M-13 30q12 -12 23 0q-11 13 -23 0" fill="' +
        pink +
        '" stroke="none"/>') +
    "</g>" +
    '<path d="M-62 13h14M42 13h14" stroke="' +
    pink +
    '" stroke-width="12"/>' +
    '<path d="M-115 0C-119 -178 119 -178 115 0L101 0C106 -149 -106 -149 -101 0Z" fill="' +
    ear +
    '"/>' +
    [1, -1]
      .map(
        (s) =>
          '<g transform="scale(' +
          s +
          ' 1) rotate(5 100 0)"><rect x="98" y="-25" width="36" height="62" rx="15" fill="' +
          ear +
          '"/><rect x="85" y="-37" width="32" height="88" rx="14" fill="' +
          ear +
          '"/><path d="M96 -23v18" stroke="white" opacity=".45"/></g>',
      )
      .join("") +
    '<path d="M104 42q-3 32 -55 20" fill="none"/><rect x="23" y="52" width="33" height="17" rx="8" fill="' +
    ink +
    '"/>'
  );
}

const moon =
  '<path fill="' +
  sun +
  '" d="M28 -129A132 132 0 1 0 123 61Q3 82 -18 -29Q-24 -89 28 -129Z"/><path d="M-105 -23q5 -35 36 -59" stroke="white" stroke-width="10" opacity=".42"/>';
function clockFace() {
  return (
    '<circle r="135" fill="' +
    lav +
    '"/><circle r="116" fill="#282c33"/>' +
    Array.from({ length: 12 }, (_, i) =>
      place('<path d="M0 -99v12" stroke="white" stroke-width="6"/>', 0, 0, 1, i * 30),
    ).join("") +
    '<path d="M0 -70V0L55 27" stroke="' +
    mint +
    '" stroke-width="14"/><circle r="11" fill="' +
    sun +
    '"/>'
  );
}
const art = {
  cover: () => svg(wave(21, 206, lav, 1, -10) + wave(432, 185, mint, 1, 13) + place(bud(), 260, 228, 1.14, -6)),
  pair: () =>
    svg(
      place(bud(lav, "#bba5ee", 1), 155, 174, 0.91, -14) +
        place(bud(mint, lav), 353, 275, 1, 10) +
        wave(379, 135, mint, 0.74, 12) +
        wave(40, 310, "#a68ae5", 0.7, -10),
    ),
  time: () =>
    svg(
      place(clockFace(), 226, 191, 1.06, -14) +
        place(bud(mint, lav, 1), 362, 312, 0.8, 11) +
        wave(364, 58, mint, 0.8, 18),
    ),
  night: () =>
    svg(
      place(moon, 229, 212, 1.15, -7) +
        place(bud(lav, mint, 2), 309, 208, 0.88, 16) +
        place(
          '<text fill="white" font-family="Segoe UI" font-weight="900" font-size="32" stroke="none">z</text>',
          393,
          102,
          1,
          -10,
        ) +
        place(
          '<text fill="' + mint + '" font-family="Segoe UI" font-weight="900" font-size="46" stroke="none">Z</text>',
          421,
          77,
          1,
          12,
        ),
    ),
  crowd: () =>
    svg(
      Array.from({ length: 9 }, (_, i) =>
        place(
          bud([pink, mint, lav, sun, lav, mint, mint, pink, sun][i], i % 2 ? "#b9a2ed" : lav, i % 3 === 0 ? 1 : 0),
          118 + (i % 3) * 143,
          96 + Math.floor(i / 3) * 123,
          0.49,
          i % 2 ? -8 : 8,
        ),
      ).join(""),
    ),
  chat: () =>
    svg(
      place(
        '<path d="M-95 0q0 -50 50 -50H82q44 0 44 47V40q0 42 -47 42H30L-25 122V82H-54q-41 0 -41 -45Z" fill="' +
          lav +
          '"/><path d="M-40 0H63M-40 31H24" stroke-width="13"/>',
        178,
        122,
        1.18,
        -10,
      ) + place(bud(mint, lav, 1), 337, 268, 0.98, 9),
    ),
  room: () =>
    svg(
      place(
        '<path d="M-90 -42H-26L57 -113V112L-26 42H-90Q-106 42 -106 24V-24Q-106 -42 -90 -42Z" fill="' +
          mint +
          '"/><path d="M-25 -41v84M88 -48q42 48 0 96M118 -78q71 78 0 156" stroke="' +
          mint +
          '" stroke-width="15"/><path d="M-26 -34v68"/>',
        232,
        186,
        1.18,
        -12,
      ) +
        place(bud(lav, pink), 160, 301, 0.42, -13) +
        wave(295, 357, lav, 0.68, 10),
    ),
};
art.photos = () => {
  const snap = (c, ear, bg, mood) =>
    '<rect x="-111" y="-128" width="222" height="254" rx="14" fill="#d7dde4"/><rect x="-95" y="-111" width="190" height="184" rx="5" fill="' +
    bg +
    '"/>' +
    place(bud(c, ear, mood), 0, -13, 0.64, -7) +
    '<path d="M-78 98h80m19 0h19" stroke="#958ead" stroke-width="8"/>';
  return svg(
    place(snap(lav, mint, "#394459", 1), 172, 172, 1, -14) + place(snap(mint, lav, "#35404f", 0), 346, 241, 1, 13),
  );
};
