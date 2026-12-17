const language = document.querySelector("#lang")
const labels = document.querySelectorAll("[data-en]")
for (const node of labels) {
  node.dataset.zh = node.textContent
  if (node.dataset.href) node.dataset.original = node.getAttribute("href")
}
function render(english) {
  document.documentElement.lang = english ? "en" : "zh-CN"
  document.title = english ? "WML Update · Cross-platform app updates" : "WML Update · 跨平台应用更新"
  language.textContent = english ? "中文" : "English"
  for (const node of labels) {
    node.textContent = english ? node.dataset.en : node.dataset.zh
    if (node.dataset.href) node.href = english ? node.dataset.href : node.dataset.original
  }
}
language.onclick = () => {
  const english = document.documentElement.lang !== "en"
  render(english)
  history.replaceState(null, "", english ? "/?lang=en" : "/")
}
render(new URLSearchParams(location.search).get("lang") === "en")
const buttons = document.querySelectorAll(".tabs button")
const examples = document.querySelectorAll(".editor pre")
buttons.forEach((button, index) => {
  button.onclick = () => {
    buttons.forEach((b, i) => b.setAttribute("aria-pressed", String(i === index)))
    examples.forEach((example, i) => example.hidden = i !== index)
  }
})
const copy = document.querySelector("#copy")
copy.onclick = async () => {
  const code = document.querySelector(".install code")
  try {
    await navigator.clipboard.writeText(code.textContent)
    copy.textContent = "✓"
    setTimeout(() => { copy.textContent = document.documentElement.lang === "en" ? "Copy" : "复制" }, 1400)
  } catch {
    window.getSelection().selectAllChildren(code)
  }
}
