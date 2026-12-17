(function () {
  "use strict";

  var COOKIE_NAME = "kudabox_theme";

  function currentTheme() {
    return document.documentElement.dataset.theme === "dark" ? "dark" : "light";
  }

  function updateLabels(theme) {
    var buttons = document.querySelectorAll("[data-theme-toggle]");
    for (var i = 0; i < buttons.length; i++) {
      buttons[i].textContent = theme === "dark" ? "Светлая" : "Тёмная";
      buttons[i].setAttribute("aria-pressed", theme === "dark" ? "true" : "false");
    }
  }

  function applyTheme(theme, persist) {
    var normalized = theme === "dark" ? "dark" : "light";
    document.documentElement.dataset.theme = normalized;
    updateLabels(normalized);
    if (persist) {
      document.cookie = COOKIE_NAME + "=" + normalized + "; path=/; max-age=31536000; samesite=lax";
    }
  }

  function toggleTheme() {
    applyTheme(currentTheme() === "dark" ? "light" : "dark", true);
  }

  document.addEventListener("click", function (event) {
    var target = event.target;
    if (!target || typeof target.closest !== "function") {
      return;
    }
    if (!target.closest("[data-theme-toggle]")) {
      return;
    }
    event.preventDefault();
    toggleTheme();
  });

  function init() {
    updateLabels(currentTheme());
  }

  if (document.readyState === "loading") {
    document.addEventListener("DOMContentLoaded", init);
  } else {
    init();
  }
})();
