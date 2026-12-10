package main

import "net/http"

func handleIndex(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path != "/" {
		http.NotFound(w, r)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	_, _ = w.Write([]byte(indexHTML))
}

const indexHTML = indexHTMLHead + themeInitJS + indexHTMLStyle + showcaseCSS + workspaceCSS + appearanceCSS + quickSetupCSS + indexHTMLBodyStart + themeButtonHTML + indexHTMLBodySettings + quickSetupStatusHTML + indexHTMLBodyMain + quickSetupModalHTML + indexHTMLBodyModals + themeControlsJS + indexHTMLScriptBase + latencyJS + showcaseJS + countryFlagJS + indexHTMLScriptMain + quickSetupJS + indexHTMLScriptTail
