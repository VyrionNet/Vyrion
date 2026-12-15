package agents

// Where agents learn from. Each source uses its public API as documented:
//
//   wikipedia  Wikipedia (MediaWiki search + TextExtracts), CC BY-SA
//   web        general web search: Brave Search API or Google Programmable
//              Search (both need the owner's own API key), then the pages
//   news       GDELT news search (free) and any RSS/Atom feeds the owner adds
//   github     GitHub repository search and READMEs
//   crypto     CoinGecko (free) or CoinMarketCap (with the owner's API key)
//   archive    Internet Archive texts; the Wayback Machine for dead links
//   scholar    OpenAlex and arXiv (titles, authors, abstracts)
//
// JSTOR has no public API and its terms forbid automated downloading, so it
// is not a source; papers hosted there often appear in OpenAlex results, and
// owners can add documents they have legal access to by hand.

import (
	"context"
	"encoding/json"
	"encoding/xml"
	"errors"
	"fmt"
	"html"
	"net/url"
	"regexp"
	"sort"
	"strings"
	"time"
)

// LearnKeys are optional API keys and feeds (kept in the data folder, 0600).
type LearnKeys struct {
	BraveKey    string   `json:"brave_key,omitempty"`
	GoogleKey   string   `json:"google_key,omitempty"`
	GoogleCX    string   `json:"google_cx,omitempty"`
	CMCKey      string   `json:"cmc_key,omitempty"`
	GitHubToken string   `json:"github_token,omitempty"`
	WikiLang    string   `json:"wiki_lang,omitempty"` // default "en"
	Feeds       []string `json:"feeds,omitempty"`     // news RSS/Atom feeds
}

// SourceInfo describes a learning source for the wallet.
type SourceInfo struct {
	ID     string `json:"id"`
	Name   string `json:"name"`
	About  string `json:"about"`
	Ready  bool   `json:"ready"`
	Needs  string `json:"needs,omitempty"`
	Active string `json:"active,omitempty"` // which provider will be used
}

// Sources lists the learning sources and whether each can be used now.
func (w *WebClient) Sources() []SourceInfo {
	k := w.keys()
	web := SourceInfo{ID: "web", Name: "Web search", About: "Searches the web and reads the best pages (robots.txt respected)."}
	switch {
	case k.BraveKey != "":
		web.Ready, web.Active = true, "Brave Search API"
	case k.GoogleKey != "" && k.GoogleCX != "":
		web.Ready, web.Active = true, "Google Programmable Search"
	default:
		web.Needs = "a Brave Search or Google Programmable Search API key (Settings → Internet learning)"
	}
	crypto := SourceInfo{ID: "crypto", Name: "Crypto market data", About: "Coin descriptions, prices, market cap and supply.", Ready: true, Active: "CoinGecko"}
	if k.CMCKey != "" {
		crypto.Active = "CoinMarketCap"
	}
	news := SourceInfo{ID: "news", Name: "News", About: "Recent articles (GDELT news search) and your RSS/Atom feeds.", Ready: true, Active: "GDELT"}
	if len(k.Feeds) > 0 {
		news.Active = fmt.Sprintf("GDELT + %d feeds", len(k.Feeds))
	}
	return []SourceInfo{
		{ID: "wikipedia", Name: "Wikipedia", About: "Encyclopedia articles (CC BY-SA; cited by title).", Ready: true, Active: "Wikipedia (" + w.lang() + ")"},
		web, news,
		{ID: "github", Name: "GitHub", About: "Repositories and their READMEs.", Ready: true, Active: "GitHub API"},
		crypto,
		{ID: "archive", Name: "Internet Archive", About: "Books and texts on archive.org; the Wayback Machine for pages that are gone.", Ready: true, Active: "archive.org"},
		{ID: "scholar", Name: "Research papers", About: "Titles and abstracts from OpenAlex and arXiv (JSTOR has no open API).", Ready: true, Active: "OpenAlex + arXiv"},
	}
}

func (w *WebClient) lang() string {
	l := strings.ToLower(strings.TrimSpace(w.keys().WikiLang))
	if l == "" || len(l) > 12 || strings.ContainsAny(l, "./:") {
		return "en"
	}
	return l
}

// webHit is one search result; Text is set when the API returns the content.
type webHit struct {
	Title   string
	URL     string
	Snippet string
	Source  string
	License string
	Text    string
	Market  bool // data that goes stale quickly
}

var errNeedKey = errors.New("needs an API key")

func (w *WebClient) apiJSON(ctx context.Context, u string, hdr map[string]string, v any) error {
	f, err := w.get(ctx, u, false, hdr)
	if err != nil {
		return err
	}
	if err := json.Unmarshal(f.Body, v); err != nil {
		return fmt.Errorf("unexpected answer from %s", hostOf(u))
	}
	return nil
}

func hostOf(u string) string {
	if p, err := url.Parse(u); err == nil {
		return p.Host
	}
	return u
}

var reTags = regexp.MustCompile(`<[^>]+>`)

func stripTags(s string) string {
	return strings.TrimSpace(html.UnescapeString(reTags.ReplaceAllString(s, "")))
}

// search queries one source.
func (w *WebClient) search(ctx context.Context, source, q string, n int) ([]webHit, error) {
	switch source {
	case "wikipedia":
		return w.wikipedia(ctx, q, n)
	case "web":
		return w.webSearch(ctx, q, n)
	case "news":
		return w.news(ctx, q, n)
	case "github":
		return w.github(ctx, q, n)
	case "crypto":
		return w.crypto(ctx, q, n)
	case "archive":
		return w.archive(ctx, q, n)
	case "scholar":
		return w.scholar(ctx, q, n)
	}
	return nil, fmt.Errorf("unknown source %q", source)
}

func (w *WebClient) wikiBase() string {
	b := w.endpoint("wikipedia")
	if strings.Contains(b, "%s") {
		b = fmt.Sprintf(b, w.lang())
	}
	return b
}

func (w *WebClient) wikipedia(ctx context.Context, q string, n int) ([]webHit, error) {
	base := w.wikiBase()
	var sr struct {
		Query struct {
			Search []struct {
				Title   string `json:"title"`
				Snippet string `json:"snippet"`
			} `json:"search"`
		} `json:"query"`
	}
	v := url.Values{"action": {"query"}, "list": {"search"}, "srsearch": {q}, "format": {"json"}, "formatversion": {"2"}, "srlimit": {fmt.Sprint(n)}, "srprop": {"snippet"}}
	if err := w.apiJSON(ctx, base+"/w/api.php?"+v.Encode(), nil, &sr); err != nil {
		return nil, err
	}
	var out []webHit
	for _, s := range sr.Query.Search {
		var ex struct {
			Query struct {
				Pages []struct {
					Title   string `json:"title"`
					Extract string `json:"extract"`
				} `json:"pages"`
			} `json:"query"`
		}
		v := url.Values{"action": {"query"}, "prop": {"extracts"}, "explaintext": {"1"}, "exsectionformat": {"plain"}, "redirects": {"1"},
			"format": {"json"}, "formatversion": {"2"}, "titles": {s.Title}}
		if err := w.apiJSON(ctx, base+"/w/api.php?"+v.Encode(), nil, &ex); err != nil || len(ex.Query.Pages) == 0 {
			continue
		}
		pg := ex.Query.Pages[0]
		if strings.TrimSpace(pg.Extract) == "" {
			continue
		}
		out = append(out, webHit{Title: pg.Title + " (Wikipedia)", URL: base + "/wiki/" + url.PathEscape(strings.ReplaceAll(pg.Title, " ", "_")),
			Snippet: stripTags(s.Snippet), Source: "wikipedia", License: "CC BY-SA 4.0 (Wikipedia)", Text: pg.Extract})
	}
	return out, nil
}

func (w *WebClient) webSearch(ctx context.Context, q string, n int) ([]webHit, error) {
	k := w.keys()
	var out []webHit
	switch {
	case k.BraveKey != "":
		var r struct {
			Web struct {
				Results []struct{ Title, URL, Description string } `json:"results"`
			} `json:"web"`
		}
		v := url.Values{"q": {q}, "count": {fmt.Sprint(min(n, 20))}}
		if err := w.apiJSON(ctx, w.endpoint("brave")+"/res/v1/web/search?"+v.Encode(), map[string]string{"X-Subscription-Token": k.BraveKey, "Accept": "application/json"}, &r); err != nil {
			return nil, err
		}
		for _, x := range r.Web.Results {
			out = append(out, webHit{Title: stripTags(x.Title), URL: x.URL, Snippet: stripTags(x.Description), Source: "web"})
		}
	case k.GoogleKey != "" && k.GoogleCX != "":
		var r struct {
			Items []struct{ Title, Link, Snippet string } `json:"items"`
		}
		v := url.Values{"key": {k.GoogleKey}, "cx": {k.GoogleCX}, "q": {q}, "num": {fmt.Sprint(min(n, 10))}}
		if err := w.apiJSON(ctx, w.endpoint("google")+"/customsearch/v1?"+v.Encode(), nil, &r); err != nil {
			return nil, err
		}
		for _, x := range r.Items {
			out = append(out, webHit{Title: x.Title, URL: x.Link, Snippet: x.Snippet, Source: "web"})
		}
	default:
		return nil, fmt.Errorf("web search %w: add a Brave Search or Google Programmable Search key in Settings → Internet learning", errNeedKey)
	}
	return out, nil
}

var reNonWord = regexp.MustCompile(`[^\p{L}\p{N} ]+`)

func (w *WebClient) news(ctx context.Context, q string, n int) ([]webHit, error) {
	var out []webHit
	var firstErr error
	words := strings.Join(strings.Fields(reNonWord.ReplaceAllString(q, " ")), " ")
	if words != "" {
		var r struct {
			Articles []struct {
				URL, Title, Domain, Language string
				Seendate                     string `json:"seendate"`
			} `json:"articles"`
		}
		gq := words
		if strings.Contains(words, " ") {
			gq = `"` + words + `"`
		}
		v := url.Values{"query": {gq}, "mode": {"artlist"}, "format": {"json"}, "maxrecords": {fmt.Sprint(min(max(n, 5), 50))}, "sort": {"hybridrel"}}
		if err := w.apiJSON(ctx, w.endpoint("gdelt")+"/api/v2/doc/doc?"+v.Encode(), nil, &r); err != nil {
			firstErr = err
		}
		for _, a := range r.Articles {
			if w.lang() == "en" && a.Language != "" && !strings.EqualFold(a.Language, "English") {
				continue
			}
			out = append(out, webHit{Title: a.Title, URL: a.URL, Snippet: a.Domain + " " + a.Seendate, Source: "news"})
			if len(out) >= n {
				break
			}
		}
	}
	terms := tokens(q)
	for _, feed := range w.keys().Feeds {
		items, err := w.feedItems(ctx, feed)
		if err != nil {
			continue
		}
		for _, it := range items {
			if overlap(terms, tokens(it.Title+" "+it.Snippet)) > 0 {
				it.Source = "news"
				out = append(out, it)
			}
		}
	}
	if len(out) == 0 && firstErr != nil {
		return nil, firstErr
	}
	return out, nil
}

func overlap(a, b []string) int {
	set := map[string]bool{}
	for _, x := range b {
		set[x] = true
	}
	n := 0
	for _, x := range a {
		if set[x] {
			n++
		}
	}
	return n
}

// feedItems reads an RSS 2.0 or Atom feed.
func (w *WebClient) feedItems(ctx context.Context, feed string) ([]webHit, error) {
	f, err := w.get(ctx, feed, true, nil)
	if err != nil {
		return nil, err
	}
	return parseFeed(f.Body)
}

func parseFeed(b []byte) ([]webHit, error) {
	var rss struct {
		Items []struct {
			Title       string `xml:"title"`
			Link        string `xml:"link"`
			Description string `xml:"description"`
			Date        string `xml:"pubDate"`
		} `xml:"channel>item"`
	}
	var atom struct {
		Entries []struct {
			Title string `xml:"title"`
			Links []struct {
				Href string `xml:"href,attr"`
				Rel  string `xml:"rel,attr"`
			} `xml:"link"`
			Summary string `xml:"summary"`
			Content string `xml:"content"`
			Updated string `xml:"updated"`
		} `xml:"entry"`
	}
	var out []webHit
	if xml.Unmarshal(b, &rss) == nil && len(rss.Items) > 0 {
		for _, it := range rss.Items {
			out = append(out, webHit{Title: stripTags(it.Title), URL: strings.TrimSpace(it.Link), Snippet: clip(stripTags(it.Description), 400)})
		}
		return out, nil
	}
	if xml.Unmarshal(b, &atom) == nil && len(atom.Entries) > 0 {
		for _, e := range atom.Entries {
			link := ""
			for _, l := range e.Links {
				if l.Rel == "" || l.Rel == "alternate" {
					link = l.Href
					break
				}
			}
			if link == "" && len(e.Links) > 0 {
				link = e.Links[0].Href
			}
			out = append(out, webHit{Title: stripTags(e.Title), URL: link, Snippet: clip(stripTags(e.Summary+" "+e.Content), 400)})
		}
		return out, nil
	}
	return nil, errors.New("not an RSS or Atom feed")
}

var reBadge = regexp.MustCompile(`(?m)^\s*(\[!\[|!\[|<img|<a href=.*<img).*$`)

func (w *WebClient) github(ctx context.Context, q string, n int) ([]webHit, error) {
	hdr := map[string]string{"Accept": "application/vnd.github+json", "X-GitHub-Api-Version": "2022-11-28"}
	if t := w.keys().GitHubToken; t != "" {
		hdr["Authorization"] = "Bearer " + t
	}
	var r struct {
		Items []struct {
			FullName    string   `json:"full_name"`
			Description string   `json:"description"`
			HTMLURL     string   `json:"html_url"`
			Stars       int      `json:"stargazers_count"`
			Language    string   `json:"language"`
			Topics      []string `json:"topics"`
			License     *struct {
				SPDX string `json:"spdx_id"`
			} `json:"license"`
			Pushed string `json:"pushed_at"`
		} `json:"items"`
	}
	v := url.Values{"q": {q}, "per_page": {fmt.Sprint(min(n, 10))}}
	if err := w.apiJSON(ctx, w.endpoint("github")+"/search/repositories?"+v.Encode(), hdr, &r); err != nil {
		return nil, err
	}
	var out []webHit
	for _, it := range r.Items {
		lic := "see repository license"
		if it.License != nil && it.License.SPDX != "" && it.License.SPDX != "NOASSERTION" {
			lic = it.License.SPDX + " (GitHub)"
		}
		head := fmt.Sprintf("GitHub repository %s\nDescription: %s\nStars: %d · Language: %s · Topics: %s · License: %s · Last push: %s",
			it.FullName, it.Description, it.Stars, it.Language, strings.Join(it.Topics, ", "), lic, it.Pushed)
		rh := map[string]string{"Accept": "application/vnd.github.raw"}
		if a := hdr["Authorization"]; a != "" {
			rh["Authorization"] = a
		}
		readme := ""
		if f, err := w.get(ctx, w.endpoint("github")+"/repos/"+it.FullName+"/readme", false, rh); err == nil {
			readme = reBadge.ReplaceAllString(string(f.Body), "")
			if len(readme) > 120<<10 {
				readme = readme[:120<<10]
			}
		}
		out = append(out, webHit{Title: it.FullName + " (GitHub)", URL: it.HTMLURL, Snippet: it.Description, Source: "github", License: lic,
			Text: head + "\n\n" + strings.TrimSpace(readme)})
	}
	return out, nil
}

func usd(f float64) string {
	switch {
	case f >= 1e9:
		return fmt.Sprintf("$%.2f billion", f/1e9)
	case f >= 1e6:
		return fmt.Sprintf("$%.2f million", f/1e6)
	case f >= 1:
		return fmt.Sprintf("$%.2f", f)
	case f > 0:
		return fmt.Sprintf("$%.6g", f)
	}
	return "n/a"
}

func num(f float64) string {
	if f <= 0 {
		return "n/a"
	}
	return fmt.Sprintf("%.0f", f)
}

func (w *WebClient) crypto(ctx context.Context, q string, n int) ([]webHit, error) {
	if w.keys().CMCKey != "" {
		return w.cmc(ctx, q, n)
	}
	var s struct {
		Coins []struct {
			ID   string `json:"id"`
			Name string `json:"name"`
			Sym  string `json:"symbol"`
			Rank int    `json:"market_cap_rank"`
		} `json:"coins"`
	}
	base := w.endpoint("coingecko")
	if err := w.apiJSON(ctx, base+"/api/v3/search?"+url.Values{"query": {q}}.Encode(), nil, &s); err != nil {
		return nil, err
	}
	var out []webHit
	for _, c := range s.Coins {
		if len(out) >= min(n, 3) {
			break
		}
		var d struct {
			Name string `json:"name"`
			Sym  string `json:"symbol"`
			Desc struct {
				En string `json:"en"`
			} `json:"description"`
			Rank   int                         `json:"market_cap_rank"`
			Algo   string                      `json:"hashing_algorithm"`
			Gen    string                      `json:"genesis_date"`
			Cats   []string                    `json:"categories"`
			Links  struct{ Homepage []string } `json:"links"`
			Market struct {
				Price  map[string]float64 `json:"current_price"`
				Cap    map[string]float64 `json:"market_cap"`
				Vol    map[string]float64 `json:"total_volume"`
				Change float64            `json:"price_change_percentage_24h"`
				Circ   float64            `json:"circulating_supply"`
				Total  float64            `json:"total_supply"`
				Max    float64            `json:"max_supply"`
			} `json:"market_data"`
			Updated string `json:"last_updated"`
		}
		v := url.Values{"localization": {"false"}, "tickers": {"false"}, "community_data": {"false"}, "developer_data": {"false"}, "sparkline": {"false"}}
		if err := w.apiJSON(ctx, base+"/api/v3/coins/"+url.PathEscape(c.ID)+"?"+v.Encode(), nil, &d); err != nil {
			continue
		}
		home := ""
		for _, h := range d.Links.Homepage {
			if h != "" {
				home = h
				break
			}
		}
		text := fmt.Sprintf("%s (%s): market data as of %s UTC (source: CoinGecko; prices change constantly)\nPrice: %s\nMarket cap: %s (rank #%d)\n24h volume: %s\n24h change: %.2f%%\nCirculating supply: %s · Total supply: %s · Max supply: %s\nHashing algorithm: %s · Genesis date: %s\nCategories: %s\nWebsite: %s\n\n%s",
			d.Name, strings.ToUpper(d.Sym), time.Now().UTC().Format("2006-01-02 15:04"), usd(d.Market.Price["usd"]), usd(d.Market.Cap["usd"]), d.Rank,
			usd(d.Market.Vol["usd"]), d.Market.Change, num(d.Market.Circ), num(d.Market.Total), num(d.Market.Max), orNA(d.Algo), orNA(d.Gen),
			strings.Join(d.Cats, ", "), orNA(home), stripTags(d.Desc.En))
		out = append(out, webHit{Title: d.Name + " (" + strings.ToUpper(d.Sym) + ") market data", URL: "https://www.coingecko.com/en/coins/" + c.ID,
			Snippet: d.Name, Source: "crypto", License: "CoinGecko data (attribution)", Text: text, Market: true})
	}
	return out, nil
}

func orNA(s string) string {
	if strings.TrimSpace(s) == "" {
		return "n/a"
	}
	return s
}

var reSymbol = regexp.MustCompile(`^[A-Za-z0-9]{2,8}$`)

func (w *WebClient) cmc(ctx context.Context, q string, n int) ([]webHit, error) {
	hdr := map[string]string{"X-CMC_PRO_API_KEY": w.keys().CMCKey, "Accept": "application/json"}
	base := w.endpoint("cmc")
	v := url.Values{"slug": {strings.ToLower(strings.Join(strings.Fields(q), "-"))}}
	if reSymbol.MatchString(strings.TrimSpace(q)) {
		v = url.Values{"symbol": {strings.ToUpper(strings.TrimSpace(q))}}
	}
	var mp struct {
		Data []struct {
			ID   int    `json:"id"`
			Name string `json:"name"`
			Sym  string `json:"symbol"`
			Slug string `json:"slug"`
		} `json:"data"`
	}
	if err := w.apiJSON(ctx, base+"/v1/cryptocurrency/map?"+v.Encode(), hdr, &mp); err != nil {
		return nil, err
	}
	var out []webHit
	for _, c := range mp.Data {
		if len(out) >= min(n, 3) {
			break
		}
		id := fmt.Sprint(c.ID)
		var info struct {
			Data map[string]struct {
				Desc string   `json:"description"`
				Cat  string   `json:"category"`
				Tags []string `json:"tags"`
				URLs struct {
					Website []string `json:"website"`
				} `json:"urls"`
				Launched string `json:"date_launched"`
			} `json:"data"`
		}
		var qt struct {
			Data map[string]struct {
				Circ  float64 `json:"circulating_supply"`
				Total float64 `json:"total_supply"`
				Max   float64 `json:"max_supply"`
				Rank  int     `json:"cmc_rank"`
				Quote map[string]struct {
					Price  float64 `json:"price"`
					Cap    float64 `json:"market_cap"`
					Vol    float64 `json:"volume_24h"`
					Change float64 `json:"percent_change_24h"`
				} `json:"quote"`
			} `json:"data"`
		}
		_ = w.apiJSON(ctx, base+"/v2/cryptocurrency/info?id="+id, hdr, &info)
		if err := w.apiJSON(ctx, base+"/v2/cryptocurrency/quotes/latest?id="+id, hdr, &qt); err != nil {
			continue
		}
		in, qd := info.Data[id], qt.Data[id]
		u := qd.Quote["USD"]
		site := ""
		if len(in.URLs.Website) > 0 {
			site = in.URLs.Website[0]
		}
		text := fmt.Sprintf("%s (%s): market data as of %s UTC (source: CoinMarketCap; prices change constantly)\nPrice: %s\nMarket cap: %s (rank #%d)\n24h volume: %s\n24h change: %.2f%%\nCirculating supply: %s · Total supply: %s · Max supply: %s\nCategory: %s · Launched: %s\nTags: %s\nWebsite: %s\n\n%s",
			c.Name, c.Sym, time.Now().UTC().Format("2006-01-02 15:04"), usd(u.Price), usd(u.Cap), qd.Rank, usd(u.Vol), u.Change,
			num(qd.Circ), num(qd.Total), num(qd.Max), orNA(in.Cat), orNA(in.Launched), strings.Join(in.Tags, ", "), orNA(site), in.Desc)
		out = append(out, webHit{Title: c.Name + " (" + c.Sym + ") market data", URL: "https://coinmarketcap.com/currencies/" + c.Slug + "/",
			Snippet: c.Name, Source: "crypto", License: "CoinMarketCap data (attribution)", Text: text, Market: true})
	}
	return out, nil
}

func (w *WebClient) archive(ctx context.Context, q string, n int) ([]webHit, error) {
	var r struct {
		Response struct {
			Docs []struct {
				ID    string          `json:"identifier"`
				Title json.RawMessage `json:"title"`
				Desc  json.RawMessage `json:"description"`
				Date  string          `json:"date"`
			} `json:"docs"`
		} `json:"response"`
	}
	v := url.Values{"q": {q + " AND mediatype:(texts)"}, "fl[]": {"identifier", "title", "description", "date"}, "rows": {fmt.Sprint(min(n, 20))}, "output": {"json"}}
	if err := w.apiJSON(ctx, w.endpoint("archive")+"/advancedsearch.php?"+v.Encode(), nil, &r); err != nil {
		return nil, err
	}
	var out []webHit
	for _, d := range r.Response.Docs {
		title, desc := flatJSON(d.Title), flatJSON(d.Desc)
		if desc == "" {
			continue
		}
		out = append(out, webHit{Title: title + " (Internet Archive)", URL: "https://archive.org/details/" + url.PathEscape(d.ID), Snippet: clip(stripTags(desc), 300),
			Source: "archive", License: "Internet Archive item (see the item page for rights)",
			Text: fmt.Sprintf("%s\nDate: %s\nInternet Archive item: %s\n\n%s", title, orNA(d.Date), d.ID, stripTags(desc))})
	}
	return out, nil
}

// flatJSON reads a string or an array of strings.
func flatJSON(raw json.RawMessage) string {
	var s string
	if json.Unmarshal(raw, &s) == nil {
		return s
	}
	var a []string
	if json.Unmarshal(raw, &a) == nil {
		return strings.Join(a, "\n")
	}
	return ""
}

// wayback finds an archived copy of a page that is gone or unreachable.
func (w *WebClient) wayback(ctx context.Context, page string) (string, error) {
	var r struct {
		Snap struct {
			Closest struct {
				Available bool   `json:"available"`
				URL       string `json:"url"`
			} `json:"closest"`
		} `json:"archived_snapshots"`
	}
	if err := w.apiJSON(ctx, w.endpoint("archive")+"/wayback/available?"+url.Values{"url": {page}}.Encode(), nil, &r); err != nil {
		return "", err
	}
	if !r.Snap.Closest.Available || r.Snap.Closest.URL == "" {
		return "", errors.New("no archived copy")
	}
	u := r.Snap.Closest.URL
	if strings.HasPrefix(u, "http://web.archive.org/") {
		u = "https://" + strings.TrimPrefix(u, "http://")
	}
	return u, nil
}

func (w *WebClient) scholar(ctx context.Context, q string, n int) ([]webHit, error) {
	var out []webHit
	var oa struct {
		Results []struct {
			ID       string           `json:"id"`
			Title    string           `json:"display_name"`
			Year     int              `json:"publication_year"`
			DOI      string           `json:"doi"`
			Cited    int              `json:"cited_by_count"`
			Abstract map[string][]int `json:"abstract_inverted_index"`
			Primary  struct {
				Landing string `json:"landing_page_url"`
				Source  *struct {
					Name string `json:"display_name"`
				} `json:"source"`
			} `json:"primary_location"`
			Authors []struct {
				Author struct {
					Name string `json:"display_name"`
				} `json:"author"`
			} `json:"authorships"`
		} `json:"results"`
	}
	v := url.Values{"search": {q}, "per-page": {fmt.Sprint(min(n/2+1, 25))}}
	errOA := w.apiJSON(ctx, w.endpoint("openalex")+"/works?"+v.Encode(), nil, &oa)
	for _, r := range oa.Results {
		abs := invertedAbstract(r.Abstract)
		if abs == "" {
			continue
		}
		var names []string
		for i, a := range r.Authors {
			if i == 5 {
				names = append(names, "et al.")
				break
			}
			names = append(names, a.Author.Name)
		}
		venue := ""
		if r.Primary.Source != nil {
			venue = r.Primary.Source.Name
		}
		link := r.DOI
		if link == "" {
			link = r.Primary.Landing
		}
		if link == "" {
			link = r.ID
		}
		out = append(out, webHit{Title: r.Title, URL: link, Snippet: clip(abs, 300), Source: "scholar", License: "abstract via OpenAlex",
			Text: fmt.Sprintf("%s\nAuthors: %s\nYear: %d · Published in: %s · Cited by: %d\nDOI/link: %s\n\nAbstract: %s", r.Title, strings.Join(names, ", "), r.Year, orNA(venue), r.Cited, link, abs)})
	}
	var ax struct {
		Entries []struct {
			ID        string `xml:"id"`
			Title     string `xml:"title"`
			Summary   string `xml:"summary"`
			Published string `xml:"published"`
			Authors   []struct {
				Name string `xml:"name"`
			} `xml:"author"`
		} `xml:"entry"`
	}
	av := url.Values{"search_query": {"all:" + q}, "start": {"0"}, "max_results": {fmt.Sprint(max(n/2, 1))}}
	f, errAX := w.get(ctx, w.endpoint("arxiv")+"/api/query?"+av.Encode(), false, nil)
	if errAX == nil {
		errAX = xml.Unmarshal(f.Body, &ax)
	}
	for _, e := range ax.Entries {
		var names []string
		for _, a := range e.Authors {
			names = append(names, a.Name)
		}
		title := strings.Join(strings.Fields(e.Title), " ")
		sum := strings.Join(strings.Fields(e.Summary), " ")
		out = append(out, webHit{Title: title + " (arXiv)", URL: strings.TrimSpace(e.ID), Snippet: clip(sum, 300), Source: "scholar", License: "arXiv abstract",
			Text: fmt.Sprintf("%s\nAuthors: %s\nPublished: %s\narXiv: %s\n\nAbstract: %s", title, strings.Join(names, ", "), e.Published, strings.TrimSpace(e.ID), sum)})
	}
	if len(out) == 0 {
		if errOA != nil {
			return nil, errOA
		}
		if errAX != nil {
			return nil, errAX
		}
	}
	return out, nil
}

// invertedAbstract rebuilds an OpenAlex abstract from its inverted index.
func invertedAbstract(inv map[string][]int) string {
	if len(inv) == 0 {
		return ""
	}
	type wp struct {
		w string
		p int
	}
	var all []wp
	for w, ps := range inv {
		for _, p := range ps {
			if p >= 0 && p < 5000 {
				all = append(all, wp{w, p})
			}
		}
	}
	sort.Slice(all, func(a, b int) bool { return all[a].p < all[b].p })
	words := make([]string, 0, len(all))
	for _, x := range all {
		words = append(words, x.w)
	}
	return strings.Join(words, " ")
}
