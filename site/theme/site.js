// Extras on top of plain HTML: theme switch, search, copy buttons and the
// current heading. The pages read fine without any of it.
(function () {
  "use strict";
  var root = document.documentElement;

  // Theme
  var button = document.getElementById("theme");
  function dark() {
    var t = root.getAttribute("data-theme");
    return t ? t === "dark" : window.matchMedia("(prefers-color-scheme: dark)").matches;
  }
  function label() { button.textContent = dark() ? "Light" : "Dark"; button.setAttribute("aria-label", "Switch to the " + (dark() ? "light" : "dark") + " theme"); }
  button.addEventListener("click", function () {
    var next = dark() ? "light" : "dark";
    root.setAttribute("data-theme", next);
    try { window.localStorage.setItem("faultbox-docs-theme", next); } catch (e) { /* not saved */ }
    label();
  });
  label();

  // The menu starts closed on small screens
  var menu = document.getElementById("menu");
  var narrow = window.matchMedia("(max-width: 860px)");
  function fold() { menu.open = !narrow.matches; }
  narrow.addEventListener("change", fold);
  fold();
  // Show the current page in a menu that is taller than the window
  var here = menu.querySelector("[aria-current]");
  if (here && !narrow.matches) menu.scrollTop = Math.max(0, here.offsetTop - menu.clientHeight / 2);

  // Copy buttons
  document.querySelectorAll("article pre").forEach(function (pre) {
    if (!navigator.clipboard) return;
    var box = document.createElement("div");
    box.className = "code";
    pre.parentNode.insertBefore(box, pre);
    box.appendChild(pre);
    var b = document.createElement("button");
    b.type = "button";
    b.textContent = "Copy";
    b.addEventListener("click", function () {
      navigator.clipboard.writeText(pre.textContent.replace(/\n$/, "")).then(function () {
        b.textContent = "Copied";
        setTimeout(function () { b.textContent = "Copy"; }, 1500);
      }, function () { b.textContent = "Failed"; });
    });
    box.appendChild(b);
  });

  // Search page titles and headings
  var input = document.getElementById("search");
  var list = document.getElementById("search-results");
  var index = null;
  function show() {
    var words = input.value.toLowerCase().split(/\s+/).filter(Boolean);
    list.textContent = "";
    list.hidden = !words.length;
    if (!index) list.hidden = true; // not loaded, or opened from disk
    if (!words.length || !index) return;
    var hits = index.filter(function (e) {
      var hay = (e.text + " " + e.page).toLowerCase();
      return words.every(function (w) { return hay.indexOf(w) !== -1; });
    });
    // Headings that hold the first word themselves come first
    hits.sort(function (a, b) {
      return (a.text.toLowerCase().indexOf(words[0]) === -1) - (b.text.toLowerCase().indexOf(words[0]) === -1);
    });
    hits.slice(0, 10).forEach(function (e) {
      var li = document.createElement("li"), a = document.createElement("a"), small = document.createElement("small");
      a.href = e.url;
      a.textContent = e.text;
      if (e.text !== e.page) { small.textContent = e.page; a.appendChild(small); }
      li.appendChild(a);
      list.appendChild(li);
    });
    if (!hits.length) {
      var none = document.createElement("li");
      none.className = "none";
      none.textContent = "Nothing found";
      list.appendChild(none);
    }
  }
  input.addEventListener("focus", function () {
    if (index) return;
    fetch("assets/search.json").then(function (r) { return r.json(); }).then(function (j) { index = j; show(); }, function () { /* opened from disk */ });
  });
  input.addEventListener("input", show);
  document.addEventListener("keydown", function (e) {
    if (e.key === "/" && !/^(INPUT|TEXTAREA)$/.test(document.activeElement.tagName)) { e.preventDefault(); input.focus(); }
    if (e.key === "Escape") { list.hidden = true; input.blur(); }
  });
  document.addEventListener("click", function (e) { if (!e.target.closest(".search")) list.hidden = true; });
  list.addEventListener("click", function () { list.hidden = true; });
  input.addEventListener("keydown", function (e) {
    var first = list.querySelector("a");
    if (e.key === "Enter" && first) first.click();
  });

  // Mark the heading being read
  var links = {};
  document.querySelectorAll(".toc a").forEach(function (a) { links[a.hash.slice(1)] = a; });
  var headings = Array.prototype.filter.call(document.querySelectorAll("article h2, article h3"), function (h) { return links[h.id]; });
  function mark() {
    var now = null;
    headings.forEach(function (h) { if (h.getBoundingClientRect().top < 120) now = h; });
    Object.keys(links).forEach(function (id) {
      if (now && now.id === id) links[id].setAttribute("aria-current", "true"); else links[id].removeAttribute("aria-current");
    });
  }
  window.addEventListener("scroll", mark, { passive: true });
  mark();
})();
