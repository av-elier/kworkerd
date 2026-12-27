/* SPEC-KMD Landing Page Script (Strict CSP: zero inline styles, zero direct style mutations).
   Coordinates cleanly with diagram.js (kwd-theme + data-theme-wired + window.KwdDiagram.initAll). */
(function () {
  "use strict";

  var THEME_KEY = "kwd-theme";
  var root = document.documentElement;

  function readStoredTheme() {
    try {
      var val = window.localStorage.getItem(THEME_KEY);
      if (val === "light" || val === "dark") {
        return val;
      }
    } catch (e) {
      /* Storage unavailable */
    }
    return null;
  }

  function writeStoredTheme(theme) {
    try {
      window.localStorage.setItem(THEME_KEY, theme);
    } catch (e) {
      /* Storage unavailable */
    }
  }

  function getEffectiveTheme() {
    var attr = root.getAttribute("data-theme");
    if (attr === "light" || attr === "dark") {
      return attr;
    }
    if (window.matchMedia && window.matchMedia("(prefers-color-scheme: dark)").matches) {
      return "dark";
    }
    return "light";
  }

  function syncThemeToggleLabel(toggle) {
    if (!toggle) {
      return;
    }
    var current = getEffectiveTheme();
    toggle.textContent = current === "dark" ? "[LIGHT]" : "[DARK]";
    toggle.setAttribute("aria-pressed", current === "dark" ? "true" : "false");
    toggle.setAttribute(
      "aria-label",
      current === "dark" ? "Switch to light archival theme" : "Switch to dark graphite theme"
    );
  }

  function ensureThemeToggle() {
    var toggle = document.getElementById("theme-toggle");
    if (!toggle || toggle.hasAttribute("data-theme-wired")) {
      return;
    }
    var saved = readStoredTheme();
    if (saved) {
      root.setAttribute("data-theme", saved);
    }
    toggle.setAttribute("data-theme-wired", "true");
    syncThemeToggleLabel(toggle);
    toggle.addEventListener("click", function () {
      var next = getEffectiveTheme() === "dark" ? "light" : "dark";
      root.setAttribute("data-theme", next);
      writeStoredTheme(next);
      syncThemeToggleLabel(toggle);
    });
  }

  function initQuickstartTabs() {
    var tablist = document.querySelector("[data-quickstart-tabs]");
    if (!tablist) {
      return;
    }
    var tabs = Array.prototype.slice.call(tablist.querySelectorAll("[data-tab]"));
    var panels = Array.prototype.slice.call(document.querySelectorAll("[data-panel]"));
    if (tabs.length === 0 || panels.length === 0) {
      return;
    }

    function activateTab(targetTab, moveFocus) {
      var targetId = targetTab.getAttribute("data-tab");
      for (var i = 0; i < tabs.length; i++) {
        var tab = tabs[i];
        var isActive = tab === targetTab;
        tab.classList.toggle("is-active", isActive);
        tab.setAttribute("aria-selected", isActive ? "true" : "false");
        tab.setAttribute("tabindex", isActive ? "0" : "-1");
      }
      for (var p = 0; p < panels.length; p++) {
        var panel = panels[p];
        var match = panel.getAttribute("data-panel") === targetId;
        panel.classList.toggle("is-hidden", !match);
        if (match) {
          panel.removeAttribute("hidden");
        } else {
          panel.setAttribute("hidden", "");
        }
      }
      if (moveFocus) {
        targetTab.focus();
      }
    }

    for (var i = 0; i < tabs.length; i++) {
      (function (tab, idx) {
        tab.addEventListener("click", function () {
          activateTab(tab, false);
        });
        tab.addEventListener("keydown", function (ev) {
          var nextIdx = -1;
          if (ev.key === "ArrowRight") {
            nextIdx = (idx + 1) % tabs.length;
          } else if (ev.key === "ArrowLeft") {
            nextIdx = (idx - 1 + tabs.length) % tabs.length;
          } else if (ev.key === "Home") {
            nextIdx = 0;
          } else if (ev.key === "End") {
            nextIdx = tabs.length - 1;
          }
          if (nextIdx >= 0) {
            ev.preventDefault();
            activateTab(tabs[nextIdx], true);
          }
        });
      })(tabs[i], i);
    }
  }

  function selectCodeFallback(el) {
    if (!window.getSelection || !document.createRange) {
      return false;
    }
    try {
      var range = document.createRange();
      range.selectNodeContents(el);
      var sel = window.getSelection();
      sel.removeAllRanges();
      sel.addRange(range);
      return true;
    } catch (e) {
      return false;
    }
  }

  function initCopyButtons() {
    var buttons = document.querySelectorAll("[data-copy-target]");
    for (var i = 0; i < buttons.length; i++) {
      (function (btn) {
        var defaultLabel = btn.textContent || "[copy]";
        var resetTimer = null;

        function setTemporaryLabel(label, copied) {
          if (resetTimer !== null) {
            window.clearTimeout(resetTimer);
          }
          btn.textContent = label;
          btn.classList.toggle("is-copied", Boolean(copied));
          resetTimer = window.setTimeout(function () {
            btn.textContent = defaultLabel;
            btn.classList.remove("is-copied");
            resetTimer = null;
          }, 1500);
        }

        btn.addEventListener("click", function () {
          var id = btn.getAttribute("data-copy-target");
          var target = id ? document.getElementById(id) : null;
          if (!target) {
            return;
          }
          var text = target.textContent || "";
          if (navigator.clipboard && typeof navigator.clipboard.writeText === "function") {
            navigator.clipboard.writeText(text).then(
              function () {
                setTemporaryLabel("Copied", true);
              },
              function () {
                selectCodeFallback(target);
                setTemporaryLabel("Select & copy", false);
              }
            );
          } else {
            selectCodeFallback(target);
            setTemporaryLabel("Select & copy", false);
          }
        });
      })(buttons[i]);
    }
  }

  function initSite() {
    if (window.KwdDiagram && typeof window.KwdDiagram.initAll === "function") {
      window.KwdDiagram.initAll();
    }
    ensureThemeToggle();
    initQuickstartTabs();
    initCopyButtons();
  }

  if (document.readyState === "loading") {
    document.addEventListener("DOMContentLoaded", initSite);
  } else {
    initSite();
  }
})();
