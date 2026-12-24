'use strict';
// Runs in <head> before the page draws, so a chosen theme shows without a flash.
// Settings → Display and alerts stores the choice in this browser only.
(function () {
  try {
    var t = localStorage.getItem('outpost.theme');
    if (t === 'light' || t === 'dark') document.documentElement.setAttribute('data-theme', t);
  } catch (e) { /* storage blocked: follow the system */ }
  // An iPhone zooms the page in when a field with text under 16 px gets the focus, and leaves it zoomed. This stops
  // that and only that: iPhones let people pinch to zoom whatever the page says. Android would obey, so it is left out.
  if (/iPhone|iPad|iPod/.test(navigator.userAgent) || (navigator.platform === 'MacIntel' && navigator.maxTouchPoints > 1)) {
    var v = document.querySelector('meta[name="viewport"]');
    if (v) v.content += ', maximum-scale=1';
  }
})();
