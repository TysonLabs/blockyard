// Blockyard page behaviour. Loaded before Alpine, so the stores exist when
// Alpine starts. Everything here is global and delegated: pages carry no
// script of their own.
(function () {
  "use strict";

  var root = document.documentElement;

  // Classes for a name-hashed identity avatar. Written out in full so the
  // Tailwind build finds them in this file.
  var avatarChips = [
    "bg-emerald-100 text-emerald-700 dark:bg-emerald-900/60 dark:text-emerald-300",
    "bg-cyan-100 text-cyan-700 dark:bg-cyan-900/60 dark:text-cyan-300",
    "bg-violet-100 text-violet-700 dark:bg-violet-900/60 dark:text-violet-300",
    "bg-indigo-100 text-indigo-700 dark:bg-indigo-900/60 dark:text-indigo-300",
    "bg-amber-100 text-amber-700 dark:bg-amber-900/60 dark:text-amber-300",
    "bg-sky-100 text-sky-700 dark:bg-sky-900/60 dark:text-sky-300",
    "bg-rose-100 text-rose-700 dark:bg-rose-900/60 dark:text-rose-300",
  ];

  function identityAvatar(name) {
    var s = String(name || "").trim().toLowerCase();
    var h = 0;
    for (var i = 0; i < s.length; i++) h = (h * 31 + s.charCodeAt(i)) >>> 0;
    var words = s.split(/\s+/).filter(Boolean);
    var initials = "?";
    if (words.length === 1) initials = words[0].slice(0, 2);
    else if (words.length > 1) initials = words[0][0] + words[words.length - 1][0];
    return { classes: avatarChips[h % avatarChips.length], initials: initials.toUpperCase() };
  }

  window.Blockyard = { identityAvatar: identityAvatar };

  document.addEventListener("alpine:init", function () {
    Alpine.store("theme", {
      dark: root.classList.contains("dark"),
      toggle: function () {
        this.dark = !this.dark;
        root.classList.toggle("dark", this.dark);
        try { localStorage.setItem("blockyard-theme", this.dark ? "dark" : "light"); } catch (e) {}
      },
    });
    Alpine.store("nav", {
      pref: root.classList.contains("nav-mini"),
      get mini() { return this.pref; },
      toggle: function () {
        this.pref = !this.pref;
        root.classList.toggle("nav-mini", this.pref);
        try { localStorage.setItem("blockyard-nav", this.pref ? "mini" : "full"); } catch (e) {}
      },
    });
  });

  // Two-step inline confirm. A form with data-confirm does not submit on the
  // first click: its button is replaced by "Confirm? / Cancel" for 4 seconds.
  var armed = new WeakMap();

  function disarm(form) {
    var state = armed.get(form);
    if (!state) return;
    clearTimeout(state.timer);
    state.box.remove();
    state.button.hidden = false;
    armed.delete(form);
  }

  document.addEventListener("submit", function (e) {
    var form = e.target;
    if (!(form instanceof HTMLFormElement) || !form.hasAttribute("data-confirm")) return;
    if (form.dataset.confirmed === "1") return;
    e.preventDefault();
    if (armed.has(form)) return;
    var button = e.submitter || form.querySelector('button[type="submit"], button:not([type])');
    if (!button) return;

    var box = document.createElement("span");
    box.className = "inline-flex items-center gap-2";
    var ok = document.createElement("button");
    ok.type = "button";
    ok.className = "btn-danger-solid btn-sm";
    ok.textContent = form.getAttribute("data-confirm-ok") || "Confirm?";
    var cancel = document.createElement("button");
    cancel.type = "button";
    cancel.className = "btn-secondary btn-sm";
    cancel.textContent = "Cancel";
    box.append(ok, cancel);

    button.hidden = true;
    button.after(box);
    var state = { box: box, button: button, timer: setTimeout(function () { disarm(form); }, 4000) };
    armed.set(form, state);
    ok.focus();

    ok.addEventListener("click", function () {
      clearTimeout(state.timer);
      form.dataset.confirmed = "1";
      form.requestSubmit(button);
    });
    cancel.addEventListener("click", function () {
      disarm(form);
      button.focus();
    });
  });

  // Double-submit guard. When a POST form really submits, its submit buttons
  // are disabled on the next tick (so the clicked button's value is sent).
  document.addEventListener("submit", function (e) {
    var form = e.target;
    if (!(form instanceof HTMLFormElement) || e.defaultPrevented) return;
    if ((form.getAttribute("method") || "").toLowerCase() !== "post" || form.hasAttribute("data-no-disable")) return;
    if (form.dataset.submitted === "1") { e.preventDefault(); return; }
    form.dataset.submitted = "1";
    setTimeout(function () {
      form.querySelectorAll('button[type="submit"], button:not([type])').forEach(function (b) { b.disabled = true; });
    }, 0);
  });

  // The back/forward cache restores a page as it was left: enable its forms.
  window.addEventListener("pageshow", function () {
    document.querySelectorAll("form").forEach(function (form) {
      delete form.dataset.submitted;
      delete form.dataset.confirmed;
      disarm(form);
      form.querySelectorAll("button").forEach(function (b) { b.disabled = false; });
    });
  });

  // A log box opens at its newest line, which is the last one.
  document.addEventListener("DOMContentLoaded", function () {
    document.querySelectorAll("[data-scroll-end]").forEach(function (el) { el.scrollTop = el.scrollHeight; });
  });

  // A page that shows a server changing state asks to be reloaded with
  // data-refresh="<seconds>". The reload waits while a person is typing or
  // has a confirm step open.
  document.addEventListener("DOMContentLoaded", function () {
    var el = document.querySelector("[data-refresh]");
    if (!el) return;
    var seconds = Math.max(2, parseInt(el.getAttribute("data-refresh"), 10) || 5);
    var tick = function () {
      var a = document.activeElement;
      var typing = a && (a.tagName === "INPUT" || a.tagName === "TEXTAREA" || a.tagName === "SELECT");
      if (typing || document.querySelector("form[data-confirm] .btn-danger-solid") || document.hidden) {
        setTimeout(tick, 1000);
        return;
      }
      window.location.reload();
    };
    setTimeout(tick, seconds * 1000);
  });

  // A success flash leaves by itself; an error stays until the next page.
  document.addEventListener("DOMContentLoaded", function () {
    document.querySelectorAll("[data-flash-dismiss]").forEach(function (el) {
      setTimeout(function () { el.remove(); }, 6000);
    });
  });
})();
