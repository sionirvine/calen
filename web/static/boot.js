// Runs before the page is drawn, so it never flashes in the wrong theme.
(() => {
  const dark = matchMedia('(prefers-color-scheme: dark)');
  window.applyTheme = choice => {
    if (choice) localStorage.theme = choice;
    const t = localStorage.theme || 'system';
    const name = t === 'system' ? (dark.matches ? 'dark' : 'light') : t;
    document.documentElement.dataset.theme = name;
    document.querySelector('meta[name=theme-color]').content = name === 'dark' ? '#161618' : '#ffffff';
  };
  dark.addEventListener('change', () => window.applyTheme());
  window.applyTheme();
})();
