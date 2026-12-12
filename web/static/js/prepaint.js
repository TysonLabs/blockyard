// Runs in <head> before the stylesheet paints: sets the theme and the
// collapsed-sidebar class on <html>, so a page load never flashes the wrong
// theme or the wide sidebar.
(function () {
  try {
    var root = document.documentElement;
    var theme = localStorage.getItem("blockyard-theme");
    if (theme === "dark" || (theme !== "light" && window.matchMedia("(prefers-color-scheme: dark)").matches)) {
      root.classList.add("dark");
    }
    if (localStorage.getItem("blockyard-nav") === "mini") root.classList.add("nav-mini");
  } catch (e) {}
})();
