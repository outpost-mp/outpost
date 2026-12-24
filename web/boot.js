'use strict';
// Starts the UI. Loaded last so every page's code exists before the first state reply is handled.
// A controller that is just restarting answers with an error or not at all: try again until it is there.
(function start() {
  api('/api/state').then((s) => s || {}, (e) => { if (e.message !== SIGNED_OUT) setTimeout(start, 2000); return null; }).then((s) => { if (s && !signIns) showApp(s.nodes && s); }); // someone may have signed in meanwhile: showing the app again would start the page over
})();
