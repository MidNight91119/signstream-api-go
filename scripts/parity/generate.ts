// Generates testdata/parity.json from the original TypeScript implementation, so the Go tests
// can check that the port gives the same answers.
//
// Run it from the original repo's apps/api directory, with no provider keys, so the gloss uses
// its rule-based fallback and the output is deterministic:
//
//   cd avatar-sign/apps/api
//   env CEREBRAS_API_KEY= EXA_API_KEY= bun /path/to/signstream-api-go/scripts/parity/generate.ts \
//     /path/to/signstream-api-go/testdata/parity.json
const root = process.cwd() + "/src/";
const cap = await import(root + "captions.ts");
const words = await import(root + "gloss/words.ts");
const timing = await import(root + "gloss/timing.ts");
const prompt = await import(root + "gloss/prompt.ts");
const exa = await import(root + "exa.ts");
const pipeline = await import(root + "pipeline.ts");
const { createGlossTranslator } = await import(root + "gloss/index.ts");

const dictionary = ["HELLO", "MY", "NAME", "I", "YOU", "GO", "STORE", "TOMORROW", "BIG", "DOG", "NOT", "UNDERSTAND", "LEARN", "TODAY", "HOT", "WATER", "WE", "THANK-YOU", "CHILD", "WANT", "THAT", "NUMBER", "MOTHER", "LIKE", "HELP"];
const dict = new Set(dictionary);

const texts = [
  "Hello everyone, my name is Bob.",
  ">> [Music] Hello <c>world</c> (applause) ♪",
  "Tom &amp; Jerry &#39;n&#x27; &quot;friends&quot;",
  "I don't understand the 3.5% rise, or the -40 drop.",
  "SPEAKER 1: We're going to the store tomorrow!",
  "Dr. Smith: it's 1,250.75 metres — that's big",
  "She can’t swim; they’re not ready.",
  "    mixed spaces\tand\nnewlines  ",
  "The kids wanted water & mom said thanks",
  "x-ray A1 3D e.g. co-op rock'n'roll .5 +7 99%",
  "[Applause] (laughter) - Hi there",
  "Volcanoes are mountains. They have hot rock inside. Some erupt often, others sleep.",
  "",
  "♪ ♫",
  "naïve café déjà vu Über 東京 2024",
  "I'm sure that he's here and you're there",
  "cannot won't shouldn't isn't",
];

const tokenLists = [
  ["HELLO", "everyone", "FS:bob"],
  ["tomorrow", "STORE", "I", "going"],
  ["FS:3.5%", "-40", "1,250.75", "+7", ".5"],
  ["kids", "WANTED", "water", "mom", "THANKS"],
  [" ", "", "FS:", "FS:O'Neil", "rock-n-roll", "DOG BIG"],
  ["NOT", "FS:NOT", "understand", "3D", "A1"],
  ["THANK-YOU", "huge", "vehicle", "nope"],
];

const captionSets = [
  [
    { start: 0, end: 2, text: "Hello my name is Bob" },
    { start: 2, end: 4, text: "Today we learn about volcanoes" },
    { start: 4, end: 6, text: "Volcanoes are hot" },
  ],
  [
    { start: 4, end: 9, text: "the second line" },
    { start: 0, end: 5, text: "the first line here" },
    { start: 9, end: 10, text: "[Music]" },
  ],
  [
    { start: 0, end: 0.4, text: "So," },
    { start: 0.4, end: 2.5, text: "let's begin." },
    { start: 5, end: 7, text: "Next part." },
  ],
  [{ start: 0, end: 20, text: "Volcanoes are mountains. They have hot rock inside. Some erupt often, others sleep." }],
  [{ start: 0, end: 24, text: Array.from({ length: 30 }, (_, i) => `w${i}`).join(" ") }],
  [
    { start: 1.25, end: 1.6, text: "I" },
    { start: 1.6, end: 1.9, text: "don't" },
    { start: 1.9, end: 13.37, text: "think that my dog, who is big, wants to go to the store tomorrow; he is not ready, and I do not understand why." },
    { start: 13.5, end: 14.2, text: "&gt;&gt; Hello" },
    { start: 30, end: 30, text: "zero length" },
  ],
  [
    { start: 0.1, end: 3.333, text: "one two three four five six seven eight nine ten eleven twelve thirteen fourteen fifteen sixteen seventeen eighteen nineteen twenty twenty-one twenty-two twenty-three" },
    { start: 2.9, end: 5.05, text: "overlapping cue that I do not like" },
    { start: 5.05, end: 5.2, text: "tiny" },
    { start: 6, end: 7.777, text: "My name is Wolfeschlegelsteinhausen" },
  ],
];

const vtts = [
  "WEBVTT\nKind: captions\n\nNOTE this is ignored\n\n1\n00:00:01.000 --> 00:00:03.500 align:start position:0%\nHello everyone,\nmy name is Bob.\n\n00:00:04.000 --> 00:00:06.000\nToday we learn about volcanoes.\n",
  "WEBVTT\r\n\r\n01:02.500 --> 01:04.000\r\nHi\r\n",
  "WEBVTT\n\n00:00:00.000 --> 00:00:02.000\nHello my name is Bob\n\n00:00:02.000 --> 00:00:04.000\nToday we learn\n",
  "﻿WEBVTT\n\n00:00:01,500 --> 00:00:02,250\nComma decimals\n\n\n\n00:00:05.000 --> 00:00:06.000\n\n",
];

const out: Record<string, unknown> = { dictionary };
out.cleanCaption = texts.map((t) => [t, cap.cleanCaptionText(t)]);
out.glossClean = texts.map((t) => [t, words.cleanText(t)]);
out.words = texts.map((t) => [t, words.words(t)]);
out.fallback = texts.map((t) => [t, words.fallbackTokens(t)]);
out.fallbackNormalized = texts.map((t) => [t, words.normalizeTokens(words.fallbackTokens(words.cleanText(t)), dict)]);
out.normalize = tokenLists.map((t) => [t, words.normalizeTokens(t, dict)]);
out.normalizeCaptions = captionSets.map((c) => [c, cap.normalizeCaptions(structuredClone(c))]);
out.parseVtt = vtts.map((v) => [v, cap.parseVtt(v)]);

// Whole-track gloss with no provider: the rule-based fallback, then timing.
const translate = createGlossTranslator({ log: () => {} });
const tracks = [];
for (const set of captionSets) {
  const normalized = cap.normalizeCaptions(structuredClone(set));
  const segments = await translate(normalized, { lang: "ASL", dictionary });
  tracks.push({ captions: normalized, prepared: words.prepareCaptions(normalized), segments, vtt: cap.toVtt(segments) });
}
out.tracks = tracks;

// The API pipeline's batching (2 captions per batch) must give the same track as one call.
const batched = [];
for (const set of captionSets) {
  const normalized = cap.normalizeCaptions(structuredClone(set));
  const { track } = await pipeline.buildSignTrack("abcdefghijk", "ASL", {
    getTranscript: async () => ({ videoId: "abcdefghijk", title: "t", description: "", durationSec: 60, captions: normalized, track: { languageCode: "en", auto: false } }),
    getContext: async () => undefined,
    textToSigns: translate,
    dictionary: () => dictionary,
    maxVideoSeconds: 900,
    batchSize: 2,
  });
  batched.push({ captions: normalized, track });
}
out.batched = batched;

out.timeSigns = [
  { captions: [{ start: 0, end: 1, text: "a" }, { start: 1.2, end: 3, text: "b" }], tokens: [["I", "MY", "HELLO", "NOT", "FS:WOLFESCHLEGEL", "STORE"], ["DOG"]] },
  { captions: [{ start: 0.1, end: 0.3, text: "a" }], tokens: [["HELLO"]] },
  { captions: [{ start: 10.01, end: 10.26, text: "a" }], tokens: [["HELLO"]] },
  { captions: [{ start: 0, end: 10, text: "a" }], tokens: [["HELLO", "FS:BOB", "YOU"]] },
  { captions: [{ start: 3.3, end: 3.9, text: "a" }, { start: 3.95, end: 6, text: "b" }], tokens: [["THAT", "I", "GO", "STORE", "NOT"], []] },
].map((c) => ({ ...c, segments: timing.timeSigns(c.captions, c.tokens), summary: timing.timingSummary(c.tokens, timing.timeSigns(c.captions, c.tokens)) }));

const ctx = { topic: "Volcanoes <and> \"lava\" & ash", names: ["Bob"], terms: [{ term: "magma", meaning: "molten rock" }] };
out.prompts = [
  { dictionary, context: null, prompt: prompt.systemPrompt(dictionary) },
  { dictionary: [], context: ctx, prompt: prompt.systemPrompt([], ctx) },
];

const long = "Lava is molten rock that flows out of a volcano during an eruption. ".repeat(8);
out.excerpt = [long, "short text", "   ", "x".repeat(400), "word ".repeat(30) + "y".repeat(300)].map((t) => [t, exa.excerpt(t) ?? ""]);
out.youtubeWatchId = [
  "https://www.youtube.com/watch?v=dQw4w9WgXcQ",
  "https://youtube.com/watch?v=dQw4w9WgXcQ&t=10",
  "https://m.youtube.com/watch?v=dQw4w9WgXcQ",
  "https://www.youtube.com/shorts/dQw4w9WgXcQ",
  "https://youtu.be/dQw4w9WgXcQ",
  "https://notyoutube.com/watch?v=dQw4w9WgXcQ",
  "https://www.youtube.com/watch?v=short",
  "not a url",
  "https://www.youtube.com/playlist?list=PL123",
].map((u) => [u, exa.youtubeWatchId(u) ?? ""]);

await Bun.write(process.argv[2]!, JSON.stringify(out, null, 1) + "\n");
console.log("wrote", process.argv[2]);
