// Keep ordinary Markdown tables useful with JavaScript disabled.
(() => {
  const article = document.querySelector(".md-content article")
  if (!article) return
  const root = document.querySelector(".md-header .md-logo")?.href
  if (!root) return
  const path = location.pathname.slice(new URL(root).pathname.length)
  const zh = path.startsWith("zh/") || path === "migration/"
  if (zh) article.lang = "zh-CN"
  const pairs = {"":"zh/", "sdk/":"zh/start/", "package-managers/":"zh/package-managers/"}
  const english = Object.keys(pairs).find(key => pairs[key] === path)
  const lang = document.createElement("a")
  lang.href = new URL(english ?? pairs[path] ?? (zh ? "./" : "zh/"), root)
  lang.hreflang = zh ? "en" : "zh-CN"
  lang.className = "language-link"
  lang.textContent = zh ? "English" : "中文"
  const site = document.createElement("a")
  site.href = zh ? "/" : "/?lang=en"
  site.className = "site-link"
  site.textContent = zh ? "官网" : "Website"
  document.querySelector(".md-header__title")?.after(site, lang)

  const sections = [...article.querySelectorAll("h2")].filter(h =>
    ["linux", "macos", "windows", "developer-tools"].includes(h.id)
  )
  if (!sections.length || !path.endsWith("package-managers/")) return
  const groups = sections.map(h => {
    const nodes = []
    for (let el = h; el && (el === h || el.tagName !== "H2"); el = el.nextElementSibling)
      nodes.push(el)
    const rows = nodes.flatMap(n => [...n.querySelectorAll("tbody tr")])
    for (const row of rows) row.cells[1].dataset.mode = row.cells[1].textContent
    return {nodes, rows, name:h.firstChild.textContent}
  })
  const bar = document.createElement("div")
  bar.className = "filters"
  const search = document.createElement("input")
  search.type = "search"
  search.placeholder = zh ? "搜索包管理器，如 Homebrew" : "Find a manager, e.g. Homebrew"
  search.setAttribute("aria-label", search.placeholder)
  function dropdown(label, options) {
    const select = document.createElement("select")
    select.setAttribute("aria-label", label)
    select.add(new Option(label, ""))
    for (const value of options) select.add(new Option(value))
    return select
  }
  const system = dropdown(zh ? "全部平台" : "All platforms", groups.map(g => g.name))
  const mode = dropdown(zh ? "全部方式" : "All methods",
    [...new Set(groups.flatMap(g => g.rows.map(row => row.cells[1].dataset.mode)))])
  const count = document.createElement("output")
  const clear = document.createElement("button")
  clear.type = "button"
  clear.textContent = zh ? "重置" : "Reset"
  function filter() {
    let total = 0
    for (const {nodes, rows, name} of groups) {
      let matches = 0
      for (const row of rows) {
        row.hidden = (system.value && system.value !== name) ||
          (mode.value && row.cells[1].dataset.mode !== mode.value) ||
          !row.textContent.toLowerCase().includes(search.value.trim().toLowerCase())
        if (!row.hidden) matches++
      }
      for (const n of nodes) n.hidden = !matches
      total += matches
    }
    count.textContent = zh ? `匹配 ${total} 行` : `${total} matching rows`
  }
  clear.onclick = () => {
    search.value = system.value = mode.value = ""
    filter()
  }
  bar.append(search, system, mode, clear, count)
  bar.addEventListener("input", filter)
  sections[0].before(bar)
  filter()
  window.addEventListener("hashchange", () => {
    const target = document.getElementById(decodeURIComponent(location.hash.slice(1)))
    if (sections.includes(target) && target.hidden) {
      clear.click()
      target.scrollIntoView()
    }
  })
})()
