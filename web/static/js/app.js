// Small progressive enhancements. Every page also works without JavaScript.
(function () {
  "use strict";

  // The clipboard API is missing on plain-HTTP installs; a copy command on a
  // temporary field still works there.
  function copyText(text) {
    if (navigator.clipboard) return navigator.clipboard.writeText(text);
    var field = document.createElement("textarea");
    field.value = text;
    field.className = "sr-only";
    document.body.appendChild(field);
    field.select();
    var ok = document.execCommand("copy");
    field.remove();
    return ok ? Promise.resolve() : Promise.reject(new Error("copy failed"));
  }

  // <button data-copy="#selector"> copies the target's value or text.
  // data-copy-lines=".item" copies one line for each item inside it instead.
  document.addEventListener("click", function (e) {
    var btn = e.target.closest("[data-copy]");
    if (!btn) return;
    var el = document.querySelector(btn.getAttribute("data-copy"));
    if (!el) return;
    var text = "value" in el ? el.value : el.textContent;
    if (btn.hasAttribute("data-copy-lines")) {
      text = Array.prototype.map.call(el.querySelectorAll(btn.getAttribute("data-copy-lines")), function (line) {
        return line.textContent.trim().replace(/\s+/g, " ");
      }).join("\n");
    }
    var label = btn.textContent;
    copyText(text).then(function () {
      btn.textContent = "Copied";
      setTimeout(function () { btn.textContent = label; }, 1500);
    }, function () {
      if (el.select) el.select();
    });
  });

  // <button data-clear="#field"> empties a search field; its form reacts to
  // the input event as if the text had been deleted by hand.
  document.addEventListener("click", function (e) {
    var btn = e.target.closest("[data-clear]");
    var field = btn && document.querySelector(btn.getAttribute("data-clear"));
    if (!field) return;
    field.value = "";
    field.focus();
    field.dispatchEvent(new Event("input", { bubbles: true }));
  });

  // The issue list shows the full message on hover only where it is cut off.
  function markFit(e) {
    var cell = e.target.closest && e.target.closest(".issue-message-cell");
    var line = cell && cell.querySelector(".issue-summary");
    if (line) cell.toggleAttribute("data-fits", line.scrollWidth <= line.clientWidth && !/…$/.test(line.textContent));
  }
  document.addEventListener("pointerover", markFit);
  document.addEventListener("focusin", markFit);

  // Chart tooltips: hover or focus a day column to see its values.
  function showTip(bar) {
    var fig = bar.closest("[data-chart]");
    if (!fig) return;
    var tip = fig.querySelector(".chart-tip");
    var plot = fig.querySelector(".chart-plot");
    var hit = bar.querySelector(".hit") || bar;
    var b = hit.getBoundingClientRect(), p = plot.getBoundingClientRect();
    fig.querySelectorAll(".active").forEach(function (el) { el.classList.remove("active"); });
    bar.classList.add("active");
    tip.textContent = bar.getAttribute("data-tip");
    tip.hidden = false;
    var x = b.left - p.left + b.width / 2;
    var half = tip.offsetWidth / 2;
    tip.style.left = Math.max(half, Math.min(p.width - half, x)) + "px";
    tip.style.top = (b.top - p.top + 8) + "px";
  }
  function hideTip(fig) {
    var tip = fig && fig.querySelector(".chart-tip");
    if (tip) tip.hidden = true;
    if (fig) fig.querySelectorAll(".active").forEach(function (el) { el.classList.remove("active"); });
  }
  document.addEventListener("pointerover", function (e) {
    var bar = e.target.closest && e.target.closest("[data-chart] .bar, [data-chart] .cell");
    if (bar) showTip(bar);
  });
  document.addEventListener("pointerout", function (e) {
    var fig = e.target.closest && e.target.closest("[data-chart]");
    if (fig && !fig.contains(e.relatedTarget)) hideTip(fig);
  });
  document.addEventListener("focusin", function (e) {
    var bar = e.target.closest && e.target.closest("[data-chart] .bar, [data-chart] .cell");
    if (bar) showTip(bar);
  });
  document.addEventListener("focusout", function (e) {
    var fig = e.target.closest && e.target.closest("[data-chart]");
    if (fig) hideTip(fig);
  });

  // Press the key in data-hotkey (e.g. "/") to focus that field, unless
  // the user is already typing somewhere.
  document.addEventListener("keydown", function (e) {
    if (e.ctrlKey || e.metaKey || e.altKey || e.key.length !== 1) return;
    var t = e.target;
    if (t.isContentEditable || /^(INPUT|TEXTAREA|SELECT)$/.test(t.tagName)) return;
    var field = document.querySelector('[data-hotkey="' + CSS.escape(e.key) + '"]');
    if (!field) return;
    e.preventDefault();
    field.focus();
    if (field.select) field.select();
  });

  // Theme switch: <button data-theme-set="system|light|dark">. The choice is
  // saved per browser; js/theme.js applies it on the next page before paint.
  var THEME_KEY = "faultbox-theme";
  function savedTheme() {
    try {
      var t = window.localStorage.getItem(THEME_KEY);
      return t === "light" || t === "dark" ? t : "system";
    } catch (e) {
      return "system";
    }
  }
  function markTheme(theme) {
    document.querySelectorAll("[data-theme-set]").forEach(function (b) {
      b.setAttribute("aria-pressed", String(b.getAttribute("data-theme-set") === theme));
    });
  }
  function setTheme(theme) {
    var root = document.documentElement;
    if (theme === "system") {
      root.removeAttribute("data-theme");
    } else {
      root.setAttribute("data-theme", theme);
    }
    try {
      if (theme === "system") {
        window.localStorage.removeItem(THEME_KEY);
      } else {
        window.localStorage.setItem(THEME_KEY, theme);
      }
    } catch (e) {
      // Not saved, but the page still switches.
    }
    markTheme(theme);
  }
  document.addEventListener("click", function (e) {
    var btn = e.target.closest && e.target.closest("[data-theme-set]");
    if (btn) setTheme(btn.getAttribute("data-theme-set"));
  });
  markTheme(savedTheme());

  // <form data-confirm="..."> asks before a plain (non-HTMX) submit.
  document.addEventListener("submit", function (e) {
    var msg = e.target.getAttribute("data-confirm");
    if (msg && !window.confirm(msg)) e.preventDefault();
  });

  // Email channels: switch off the fields of the provider that isn't chosen
  // (CSS hides them), so the browser checks and sends only the visible ones.
  function syncProvider() {
    var chosen = document.querySelector('.channel-editor input[name="provider"]:checked');
    if (!chosen) return;
    document.querySelectorAll(".channel-editor fieldset[data-provider]").forEach(function (set) {
      set.disabled = set.getAttribute("data-provider") !== chosen.value;
      set.querySelectorAll("[data-required]").forEach(function (el) { el.required = true; });
    });
  }
  document.addEventListener("change", function (e) {
    if (e.target.name === "provider") syncProvider();
    // The usual port follows the security mode, unless another port was typed.
    if (e.target.name === "security" && e.target.form) {
      var port = e.target.form.querySelector('input[name="port"]');
      var usual = e.target.selectedOptions[0].getAttribute("data-port");
      if (port && usual && /^(|465|587)$/.test(port.value)) port.value = usual;
    }
  });
  window.addEventListener("pageshow", syncProvider); // Back can restore the other choice
  syncProvider();

  // Issue bulk actions use associated checkboxes so the table can remain
  // semantic and the action bar can stay above the horizontally scrollable table.
  // Read the form's ID with getAttribute: the checkboxes are named "id", so
  // form.id returns them instead of the ID.
  function bulkBoxes(form) {
    return document.querySelectorAll('input[type="checkbox"][form="' + CSS.escape(form.getAttribute("id")) + '"][name="id"]');
  }
  // Show how many issues are selected; the action needs at least one.
  function syncBulk() {
    document.querySelectorAll("form[data-bulk]").forEach(function (form) {
      var boxes = bulkBoxes(form), n = 0;
      boxes.forEach(function (box) { if (box.checked) n++; });
      var count = form.querySelector("[data-bulk-count]");
      if (count) {
        count.textContent = " · " + n + " selected";
        count.hidden = n === 0;
      }
      form.classList.toggle("has-selection", n > 0);
      form.querySelectorAll("[data-bulk-control]").forEach(function (el) { el.disabled = n === 0; });
      var master = document.querySelector('[data-select-all="' + CSS.escape(form.getAttribute("id")) + '"]');
      if (master) {
        master.checked = n > 0 && n === boxes.length;
        master.indeterminate = n > 0 && n < boxes.length;
      }
    });
  }
  document.addEventListener("change", function (e) {
    var master = e.target.closest && e.target.closest("[data-select-all]");
    if (master) {
      var form = document.getElementById(master.getAttribute("data-select-all"));
      if (form) bulkBoxes(form).forEach(function (box) { box.checked = master.checked; });
    }
    if (master || (e.target.name === "id" && e.target.form && e.target.form.hasAttribute("data-bulk"))) syncBulk();
  });
  document.addEventListener("htmx:afterSettle", syncBulk);

  // A row far down the Jobs page opens another tab: show its start.
  document.addEventListener("htmx:afterSettle", function (e) {
    if (e.target.id === "job-tables" && e.target.getBoundingClientRect().top < 0) e.target.scrollIntoView();
  });
  window.addEventListener("pageshow", syncBulk); // Back can restore ticked boxes
  syncBulk();

  // The menu scrolls sideways on small screens and down in short windows:
  // bring the current page's link into view.
  var current = document.querySelector('.nav-scroll [aria-current="page"]');
  if (current) current.scrollIntoView({ block: "nearest", inline: "center" });

  // <details data-menu> dropdowns close on Escape, on a click outside, and
  // when another menu opens.
  function closeMenus(except) {
    document.querySelectorAll("details[data-menu][open]").forEach(function (m) {
      if (m !== except) m.removeAttribute("open");
    });
  }
  document.addEventListener("click", function (e) {
    closeMenus(e.target.closest && e.target.closest("details[data-menu]"));
  });
  // A long menu has a search field that narrows its links. It only works with
  // this script, so it's hidden without it.
  document.addEventListener("toggle", function (e) {
    var field = e.target.open && e.target.querySelector && e.target.querySelector("[data-menu-search]");
    if (!field) return;
    field.closest(".menu-search").hidden = false;
    field.value = "";
    filterMenu(field);
    field.focus();
  }, true);
  document.addEventListener("input", function (e) {
    if (e.target.matches("[data-menu-search]")) filterMenu(e.target);
  });
  function filterMenu(field) {
    var text = field.value.trim().toLowerCase(), any = false;
    var menu = field.closest(".menu-panel");
    menu.querySelectorAll("[data-menu-option]").forEach(function (o) {
      o.hidden = o.dataset.menuOption.toLowerCase().indexOf(text) < 0;
      any = any || !o.hidden;
    });
    menu.querySelector("[data-menu-none]").hidden = any;
  }
  document.addEventListener("keydown", function (e) {
    if (e.key !== "Escape") return;
    var open = document.querySelector("details[data-menu][open]");
    if (!open) return;
    open.removeAttribute("open");
    var summary = open.querySelector("summary");
    if (summary) summary.focus();
  });
})();
