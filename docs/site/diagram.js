/* SPEC-KMD Interactive Diagram Controller (Strict CSP: zero inline styles, zero DOM style mutations).
   Exposes window.KwdDiagram = { initPlate, initAll } and auto-initializes on DOM ready. */
(function () {
  "use strict";

  var THEME_KEY = "kwd-theme";
  var PLAY_INTERVAL_MS = 3200;
  var root = document.documentElement;
  root.classList.add("js-ready");

  function readStoredTheme() {
    try {
      var val = window.localStorage.getItem(THEME_KEY);
      if (val === "light" || val === "dark") {
        return val;
      }
    } catch (e) {
      /* Storage unavailable (private mode or restricted origin) */
    }
    return null;
  }

  function writeStoredTheme(theme) {
    try {
      window.localStorage.setItem(THEME_KEY, theme);
    } catch (e) {
      /* Ignore storage write failures */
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

  var themeEventsWired = false;

  function initTheme() {
    var saved = readStoredTheme();
    if (saved) {
      root.setAttribute("data-theme", saved);
    }

    var toggle = document.getElementById("theme-toggle");
    if (toggle && !toggle.hasAttribute("data-theme-wired")) {
      toggle.setAttribute("data-theme-wired", "true");
      syncThemeToggleLabel(toggle);
      toggle.addEventListener("click", function () {
        var next = getEffectiveTheme() === "dark" ? "light" : "dark";
        root.setAttribute("data-theme", next);
        writeStoredTheme(next);
        syncThemeToggleLabel(toggle);
      });
    }

    if (!themeEventsWired) {
      themeEventsWired = true;
      window.addEventListener("storage", function (ev) {
        if (ev.key === THEME_KEY && (ev.newValue === "light" || ev.newValue === "dark")) {
          root.setAttribute("data-theme", ev.newValue);
          syncThemeToggleLabel(document.getElementById("theme-toggle"));
        }
      });
    }
  }

  var reducedMotionQuery = window.matchMedia
    ? window.matchMedia("(prefers-reduced-motion: reduce)")
    : null;

  function prefersReducedMotion() {
    return Boolean(reducedMotionQuery && reducedMotionQuery.matches);
  }

  function pad2(n) {
    return n < 10 ? "0" + String(n) : String(n);
  }

  function parseStepList(raw) {
    if (!raw) {
      return null;
    }
    var parts = raw.trim().split(/\s+/);
    var out = [];
    for (var i = 0; i < parts.length; i++) {
      var num = parseInt(parts[i], 10);
      if (!isNaN(num)) {
        out.push(num);
      }
    }
    return out.length > 0 ? out : null;
  }

  function containsStep(list, step) {
    if (!list) {
      return false;
    }
    for (var i = 0; i < list.length; i++) {
      if (list[i] === step) {
        return true;
      }
    }
    return false;
  }

  function hasStepBefore(list, step) {
    if (!list) {
      return false;
    }
    for (var i = 0; i < list.length; i++) {
      if (list[i] < step && list[i] > 0) {
        return true;
      }
    }
    return false;
  }

  function isInteractiveTarget(el) {
    if (!el || !el.closest) {
      return false;
    }
    return Boolean(el.closest("input, textarea, select, a, button, [contenteditable]"));
  }

  var controllers = [];

  function initPlate(plate) {
    if (!plate || plate.hasAttribute("data-diagram-ready")) {
      return null;
    }
    plate.setAttribute("data-diagram-ready", "true");

    var totalSteps = parseInt(plate.getAttribute("data-steps"), 10);
    if (isNaN(totalSteps) || totalSteps < 0) {
      totalSteps = 0;
    }

    var currentStep = parseInt(plate.getAttribute("data-step"), 10);
    if (isNaN(currentStep) || currentStep < 0 || currentStep > totalSteps) {
      currentStep = 0;
    }

    var captions = {};
    var captionItems = plate.querySelectorAll(".diag-captions > li[data-caption-step]");
    for (var c = 0; c < captionItems.length; c++) {
      var li = captionItems[c];
      var idx = parseInt(li.getAttribute("data-caption-step"), 10);
      if (!isNaN(idx)) {
        captions[idx] = {
          label: li.getAttribute("data-label") || (idx === 0 ? "OVERVIEW" : "STEP " + pad2(idx)),
          text: (li.textContent || "").trim()
        };
      }
    }

    var svgNodes = plate.querySelectorAll(
      ".diag-svg [data-steps], .diag-svg [data-persist], .diag-svg [data-only-steps]"
    );
    var tracked = [];
    for (var s = 0; s < svgNodes.length; s++) {
      var node = svgNodes[s];
      tracked.push({
        el: node,
        steps: parseStepList(node.getAttribute("data-steps")),
        onlySteps: parseStepList(node.getAttribute("data-only-steps")),
        persist: node.getAttribute("data-persist") || ""
      });
    }

    var badgeEl = plate.querySelector('[data-role="step-badge"]');
    var textEl = plate.querySelector('[data-role="step-text"]');
    var scrubber = plate.querySelector('[data-role="scrubber"]');
    var playBtn = plate.querySelector('[data-action="play"]');
    var prevBtn = plate.querySelector('[data-action="prev"]');
    var nextBtn = plate.querySelector('[data-action="next"]');
    var resetBtn = plate.querySelector('[data-action="reset"]');
    var pills = plate.querySelectorAll("[data-goto]");

    var playTimer = null;

    function updatePlayButton() {
      if (!playBtn) {
        return;
      }
      var playing = playTimer !== null;
      playBtn.setAttribute("aria-pressed", playing ? "true" : "false");
      playBtn.textContent = playing ? "Pause" : "Play";
      if (prefersReducedMotion()) {
        playBtn.setAttribute(
          "title",
          "Auto-play paused by prefers-reduced-motion; use Prev, Next, or step tabs"
        );
      } else {
        playBtn.removeAttribute("title");
      }
    }

    function stopPlay() {
      if (playTimer !== null) {
        window.clearInterval(playTimer);
        playTimer = null;
      }
      updatePlayButton();
    }

    function applyStep(next) {
      var step = next;
      if (step < 0) {
        step = totalSteps;
      } else if (step > totalSteps) {
        step = 0;
      }
      currentStep = step;
      plate.setAttribute("data-step", String(step));

      for (var i = 0; i < tracked.length; i++) {
        var item = tracked[i];
        var cls = item.el.classList;
        cls.remove("is-active", "is-traced", "is-dimmed", "is-context", "is-step-hidden");

        if (item.onlySteps) {
          if (!containsStep(item.onlySteps, step)) {
            cls.add("is-step-hidden");
          } else if (step > 0) {
            cls.add("is-active");
          }
          continue;
        }

        if (step === 0) {
          continue;
        }

        if (containsStep(item.steps, step)) {
          cls.add("is-active");
        } else if (item.persist === "always") {
          cls.add("is-context");
        } else if (hasStepBefore(item.steps, step)) {
          cls.add("is-traced");
        } else {
          cls.add("is-dimmed");
        }
      }

      var cap = captions[step] || {
        label: step === 0 ? "OVERVIEW" : "STEP " + pad2(step),
        text: ""
      };
      var badgeLabel = "STEP " + pad2(step) + "/" + pad2(totalSteps) + " \u00b7 " + cap.label;
      if (badgeEl) {
        badgeEl.textContent = badgeLabel;
      }
      if (textEl) {
        textEl.textContent = cap.text;
      }

      if (scrubber) {
        scrubber.value = String(step);
        scrubber.setAttribute("aria-valuetext", badgeLabel + " \u2014 " + cap.text);
      }

      for (var p = 0; p < pills.length; p++) {
        var pill = pills[p];
        var target = parseInt(pill.getAttribute("data-goto"), 10);
        var active = target === step;
        pill.classList.toggle("is-current", active);
        pill.setAttribute("aria-selected", active ? "true" : "false");
      }
    }

    function startPlay() {
      if (totalSteps <= 0 || prefersReducedMotion()) {
        stopPlay();
        return;
      }
      stopPlay();
      if (currentStep === 0 || currentStep >= totalSteps) {
        applyStep(1);
      }
      playTimer = window.setInterval(function () {
        if (prefersReducedMotion() || document.hidden) {
          stopPlay();
          return;
        }
        applyStep(currentStep >= totalSteps ? 0 : currentStep + 1);
      }, PLAY_INTERVAL_MS);
      updatePlayButton();
    }

    function togglePlay() {
      if (playTimer !== null) {
        stopPlay();
      } else {
        startPlay();
      }
    }

    function stepNext() {
      stopPlay();
      applyStep(currentStep >= totalSteps ? 0 : currentStep + 1);
    }

    function stepPrev() {
      stopPlay();
      applyStep(currentStep <= 0 ? totalSteps : currentStep - 1);
    }

    function stepReset() {
      stopPlay();
      applyStep(0);
    }

    if (playBtn) {
      playBtn.addEventListener("click", togglePlay);
    }
    if (prevBtn) {
      prevBtn.addEventListener("click", stepPrev);
    }
    if (nextBtn) {
      nextBtn.addEventListener("click", stepNext);
    }
    if (resetBtn) {
      resetBtn.addEventListener("click", stepReset);
    }

    if (scrubber) {
      var onScrub = function () {
        stopPlay();
        var val = parseInt(scrubber.value, 10);
        applyStep(isNaN(val) ? 0 : val);
      };
      scrubber.addEventListener("input", onScrub);
      scrubber.addEventListener("change", onScrub);
    }

    for (var k = 0; k < pills.length; k++) {
      (function (btn) {
        btn.addEventListener("click", function () {
          stopPlay();
          var target = parseInt(btn.getAttribute("data-goto"), 10);
          applyStep(isNaN(target) ? 0 : target);
        });
      })(pills[k]);
    }

    function handleKeydown(ev) {
      if (ev.defaultPrevented || ev.metaKey || ev.ctrlKey || ev.altKey) {
        return;
      }
      if (isInteractiveTarget(ev.target)) {
        return;
      }

      if (ev.key === "ArrowRight") {
        ev.preventDefault();
        stepNext();
      } else if (ev.key === "ArrowLeft") {
        ev.preventDefault();
        stepPrev();
      } else if (ev.key === " " || ev.key === "Spacebar") {
        ev.preventDefault();
        togglePlay();
      } else if (ev.key === "Home" || ev.key === "0") {
        ev.preventDefault();
        stepReset();
      } else if (ev.key === "End") {
        ev.preventDefault();
        stopPlay();
        applyStep(totalSteps);
      } else if (ev.key >= "1" && ev.key <= "9") {
        var digit = parseInt(ev.key, 10);
        if (digit <= totalSteps) {
          ev.preventDefault();
          stopPlay();
          applyStep(digit);
        }
      }
    }

    plate.addEventListener("keydown", handleKeydown);

    applyStep(currentStep);
    updatePlayButton();

    var api = {
      plate: plate,
      goTo: function (n) {
        stopPlay();
        applyStep(n);
      },
      next: stepNext,
      prev: stepPrev,
      reset: stepReset,
      play: startPlay,
      pause: stopPlay,
      handleKeydown: handleKeydown
    };
    controllers.push(api);
    return api;
  }

  var globalEventsWired = false;

  function wireGlobalEvents() {
    if (globalEventsWired) {
      return;
    }
    globalEventsWired = true;

    document.addEventListener("visibilitychange", function () {
      if (document.hidden) {
        for (var i = 0; i < controllers.length; i++) {
          controllers[i].pause();
        }
      }
    });

    if (reducedMotionQuery) {
      var onMotionChange = function () {
        if (prefersReducedMotion()) {
          for (var i = 0; i < controllers.length; i++) {
            controllers[i].pause();
          }
        }
      };
      if (reducedMotionQuery.addEventListener) {
        reducedMotionQuery.addEventListener("change", onMotionChange);
      } else if (reducedMotionQuery.addListener) {
        reducedMotionQuery.addListener(onMotionChange);
      }
    }

    if (document.body && document.body.classList.contains("plate-page")) {
      document.addEventListener("keydown", function (ev) {
        if (controllers.length === 0) {
          return;
        }
        var primary = controllers[0];
        if (primary.plate.contains(ev.target)) {
          return;
        }
        primary.handleKeydown(ev);
      });
    }
  }

  function initAll() {
    initTheme();
    wireGlobalEvents();
    var plates = document.querySelectorAll(".diag-plate[data-diagram]");
    for (var i = 0; i < plates.length; i++) {
      initPlate(plates[i]);
    }
  }

  window.KwdDiagram = {
    initPlate: initPlate,
    initAll: initAll
  };

  if (document.readyState === "loading") {
    document.addEventListener("DOMContentLoaded", initAll);
  } else {
    initAll();
  }
})();
