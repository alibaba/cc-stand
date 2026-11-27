#!/usr/bin/env node

const fs = require("fs");
const path = require("path");
const { execFileSync } = require("child_process");

const repoRoot = path.resolve(__dirname, "..");
const defaultOut = path.join(repoRoot, "page", "aone-pages-skill", "contributors.json");
const defaultOverrides = path.join(repoRoot, "page", "aone-pages-skill", "contributors.overrides.json");

const args = process.argv.slice(2);
const outputPath = valueFor("--output") || process.env.CONTRIBUTORS_OUTPUT || defaultOut;
const overridesPath = valueFor("--overrides") || process.env.CONTRIBUTORS_OVERRIDES || defaultOverrides;

function valueFor(flag) {
  const idx = args.indexOf(flag);
  if (idx === -1) return "";
  return args[idx + 1] || "";
}

function readJson(file, fallback) {
  try {
    return JSON.parse(fs.readFileSync(file, "utf8"));
  } catch {
    return fallback;
  }
}

function normalizeEmail(email) {
  return String(email || "").trim().toLowerCase();
}

function normalizeName(name) {
  return String(name || "").trim().toLowerCase();
}

function idFromAuthor(name, email) {
  const local = normalizeEmail(email).split("@")[0];
  const raw = local || normalizeName(name).replace(/[^a-z0-9._-]+/g, "-");
  return raw.replace(/^-+|-+$/g, "") || "unknown";
}

function avatarFromEmployeeNo(employeeNo) {
  if (!employeeNo) return "";
  return `https://work.alibaba-inc.com/photo/${encodeURIComponent(String(employeeNo))}.jpg?`;
}

function profileUrlFromId(id) {
  if (!id) return "";
  return `https://code.alibaba-inc.com/u/${encodeURIComponent(String(id))}`;
}

function employeeNoRank(employeeNo) {
  if (!employeeNo) return Number.MAX_SAFE_INTEGER;
  const numeric = Number.parseInt(String(employeeNo).replace(/\D/g, ""), 10);
  return Number.isFinite(numeric) ? numeric : Number.MAX_SAFE_INTEGER;
}

function loadGitAuthors() {
  const out = execFileSync(
    "git",
    ["-C", repoRoot, "log", "--format=%aN%x09%aE%x09%aI", "--no-merges"],
    { encoding: "utf8", stdio: ["ignore", "pipe", "pipe"] },
  );
  return out.split(/\r?\n/).filter(Boolean).map((line) => {
    const [name, email, committedAt] = line.split("\t");
    return { name: name || "", email: email || "", committedAt: committedAt || "" };
  });
}

function buildIndexes(overrides) {
  const byEmail = new Map();
  const byName = new Map();
  const contributors = overrides.contributors || {};
  for (const [id, entry] of Object.entries(contributors)) {
    for (const email of entry.emails || []) {
      byEmail.set(normalizeEmail(email), id);
    }
    for (const name of entry.names || []) {
      byName.set(normalizeName(name), id);
    }
  }
  return { byEmail, byName };
}

function isExcluded(author, overrides) {
  const email = normalizeEmail(author.email);
  const name = normalizeName(author.name);
  const excludedEmails = new Set((overrides.exclude?.emails || []).map(normalizeEmail));
  const excludedNames = new Set((overrides.exclude?.names || []).map(normalizeName));
  if (!email && !name) return true;
  if (excludedEmails.has(email) || excludedNames.has(name)) return true;
  return /(^|[-_.])(bot|ci|actions?)([-_.]|$)/i.test(name) || /(^|[-_.])(bot|ci|actions?)([-_.]|$)/i.test(email);
}

function resolveContributorId(author, indexes) {
  const email = normalizeEmail(author.email);
  const name = normalizeName(author.name);
  return indexes.byEmail.get(email) || indexes.byName.get(name) || idFromAuthor(author.name, author.email);
}

function preferredName(names, emails, id) {
  const candidates = [...names].filter(Boolean);
  const human = candidates.find((name) => !/^[a-z0-9._-]+$/i.test(name));
  if (human) return human;
  if (candidates[0]) return candidates[0];
  const email = [...emails][0] || "";
  return email.split("@")[0] || id;
}

function isInternalEmail(emails) {
  return [...emails].some((e) => /@alibaba-inc\.com$/i.test(e));
}

function dwsLookup(query) {
  try {
    const out = execFileSync(
      "dws",
      ["contact", "user", "search", "--query", query, "--format", "json"],
      { encoding: "utf8", stdio: ["ignore", "pipe", "pipe"], timeout: 10000 },
    );
    const data = JSON.parse(out);
    if (!data.success || !data.result?.length) return null;
    const u = data.result[0];
    return { displayName: u.name || "", alias: u.flowerName || u.nick || "", employeeNo: u.userId || "" };
  } catch {
    return null;
  }
}

function buildContributors(authors, overrides) {
  const indexes = buildIndexes(overrides);
  const groups = new Map();

  for (const author of authors) {
    if (isExcluded(author, overrides)) continue;
    const id = resolveContributorId(author, indexes);
    if (!groups.has(id)) {
      groups.set(id, {
        id,
        names: new Set(),
        emails: new Set(),
        commitCount: 0,
        firstCommitAt: "",
        lastCommitAt: "",
      });
    }
    const group = groups.get(id);
    if (author.name) group.names.add(author.name);
    if (author.email) group.emails.add(author.email);
    group.commitCount += 1;
    if (!group.firstCommitAt || author.committedAt < group.firstCommitAt) group.firstCommitAt = author.committedAt;
    if (!group.lastCommitAt || author.committedAt > group.lastCommitAt) group.lastCommitAt = author.committedAt;
  }

  const pinned = overrides.ranking?.pinned || [];
  const pinnedIndex = new Map(pinned.map((id, idx) => [id, idx]));

  return [...groups.values()].map((group) => {
    const entry = overrides.contributors?.[group.id] || {};
    const internal = isInternalEmail(group.emails);
    const needsLookup = internal && (!entry.displayName || !entry.alias || !entry.employeeNo);
    const dws = needsLookup ? dwsLookup(group.id) : null;
    if (dws) console.log(`contributors: dws lookup ${group.id} → ${dws.displayName} (${dws.alias}, ${dws.employeeNo})`);
    const employeeNo = entry.employeeNo || dws?.employeeNo || "";
    const name = entry.displayName || dws?.displayName || entry.realName || preferredName(group.names, group.emails, group.id);
    const alias = entry.alias || dws?.alias || "";
    const avatar = avatarFromEmployeeNo(employeeNo) || entry.avatar || "";
    return {
      id: group.id,
      name,
      alias,
      employeeNo,
      avatar,
      profileUrl: entry.profileUrl || profileUrlFromId(group.id),
      commitCount: group.commitCount,
      firstCommitAt: group.firstCommitAt,
      lastCommitAt: group.lastCommitAt,
      pinned: pinnedIndex.has(group.id),
    };
  }).sort((a, b) => {
    const ap = pinnedIndex.has(a.id) ? pinnedIndex.get(a.id) : Number.MAX_SAFE_INTEGER;
    const bp = pinnedIndex.has(b.id) ? pinnedIndex.get(b.id) : Number.MAX_SAFE_INTEGER;
    if (ap !== bp) return ap - bp;
    if (a.commitCount !== b.commitCount) return b.commitCount - a.commitCount;
    const ae = employeeNoRank(a.employeeNo);
    const be = employeeNoRank(b.employeeNo);
    if (ae !== be) return ae - be;
    if (a.lastCommitAt !== b.lastCommitAt) return b.lastCommitAt.localeCompare(a.lastCommitAt);
    return a.name.localeCompare(b.name, "zh-CN");
  });
}

function fallbackContributors() {
  const existing = readJson(defaultOut, []);
  const contributors = Array.isArray(existing) ? existing : existing.contributors || [];
  return contributors.map((c, index) => ({
    id: c.id || `fallback-${index}`,
    name: c.name || "",
    alias: c.alias || "",
    employeeNo: c.employeeNo || "",
    avatar: c.avatar || "",
    profileUrl: c.profileUrl || profileUrlFromId(c.id),
    commitCount: c.commitCount || 0,
    firstCommitAt: c.firstCommitAt || "",
    lastCommitAt: c.lastCommitAt || "",
    pinned: Boolean(c.pinned),
  })).filter((c) => c.name);
}

function warnIncomplete(contributors) {
  const incomplete = contributors.filter((c) => !c.employeeNo || !c.alias);
  if (!incomplete.length) return;
  console.warn(`contributors: ${incomplete.length} contributor(s) still incomplete after dws lookup:`);
  for (const c of incomplete) {
    const missing = [];
    if (!c.alias) missing.push("alias");
    if (!c.employeeNo) missing.push("employeeNo");
    console.warn(`  - ${c.id} (name="${c.name}", missing: ${missing.join(", ")})`);
  }
}

function writeSnapshot(snapshot) {
  fs.mkdirSync(path.dirname(outputPath), { recursive: true });
  fs.writeFileSync(outputPath, `${JSON.stringify(snapshot, null, 2)}\n`);
  console.log(`contributors: wrote ${snapshot.contributors.length} entries to ${path.relative(repoRoot, outputPath)}`);
}

const overrides = readJson(overridesPath, {});
try {
  const contributors = buildContributors(loadGitAuthors(), overrides);
  warnIncomplete(contributors);
  writeSnapshot({
    generatedAt: new Date().toISOString(),
    source: "git-log",
    stale: false,
    ranking: {
      pinnedFirst: true,
      then: "commitCount desc, employeeNo asc, lastCommitAt desc, name asc",
      excluded: "merge commits, configured excludes, bot-like authors",
    },
    contributors,
  });
} catch (err) {
  console.warn(`contributors: generation failed: ${err.message}`);
  writeSnapshot({
    generatedAt: new Date().toISOString(),
    source: "fallback",
    stale: true,
    ranking: {
      pinnedFirst: true,
      then: "commitCount desc, employeeNo asc, lastCommitAt desc, name asc",
      excluded: "merge commits, configured excludes, bot-like authors",
    },
    contributors: fallbackContributors(),
  });
}
