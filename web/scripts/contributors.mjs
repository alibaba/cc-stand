import { readFileSync } from "node:fs"
import { pathToFileURL } from "node:url"

// 首发只有一次公开提交。固定开源前的非合并提交数降序，提交数相同沿用首发署名顺序。
// 这里只保留公开账号，名单、头像和链接仍从 GitHub 获取。
const founding = [
  "XinhhD", "dark2momo", "Mo-Jiao", "hugsun", "yangxk1", "Thomstrong",
  "pengboyu-dev", "pangpangDaddy", "Accelerator1996", "lucusfly", "zhangtyzzz",
  "MiD10", "agent-creativity", "RichardLee6647", "BruceChenSF", "Scott-lzh",
  "lishengzxc", "free6om", "sunflower-zzn", "xdlkc", "WhyAqc", "chnshanerao",
  "ChardRi", "wenyuanyu", "qingpao523", "Rio0305", "Sknife9", "junyi1313",
  "pusongyang", "dhjy666666", "839284824", "Light-V",
]
const rank = new Map(founding.map((login, index) => [login.toLowerCase(), index]))

export function contributors(pages) {
  // GitHub history 逆序分页。先按提交时间还原先后，保留同一次提交内的署名顺序。
  const commits = pages.flatMap(page => page.data.repository.defaultBranchRef.target.history.nodes)
    .reverse().sort((a, b) => Date.parse(a.committedDate) - Date.parse(b.committedDate))
  const people = new Map()
  for (const commit of commits) {
    for (const { name, user } of commit.authors.nodes) {
      const login = (user?.login || name || "").trim()
      if (!login || /\[bot\]$/i.test(login)) continue
      const key = login.toLowerCase()
      // 署名尚未关联 GitHub 账号时，保留公开提交链接，之后补齐资料而不改变顺序。
      if (!people.has(key) || (user && !people.get(key).avatar_url)) {
        people.set(key, {
          login, html_url: user?.url || commit.url, avatar_url: user?.avatarUrl || null,
        })
      }
    }
  }
  const order = person => rank.get(person.login.toLowerCase()) ?? founding.length
  return [...people.values()].sort((a, b) => order(a) - order(b))
}

if (process.argv[1] && import.meta.url === pathToFileURL(process.argv[1]).href) {
  const pages = JSON.parse(readFileSync(0, "utf8"))
  console.log(JSON.stringify(contributors(pages), null, 2))
}
