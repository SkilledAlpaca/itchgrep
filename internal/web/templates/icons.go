package templates

// FaviconSVG is the site icon, simplified for small sizes: the Search Lens (a
// magnifying glass with the command prompt inside, in the outline style of the
// FleeceForge tool logos) with fewer details than the header's full logo, which
// is static/logo.svg. layout.templ links it at /favicon.svg, and /favicon.ico
// serves it for anything that never renders our head (Cloudflare challenge
// pages, bots, feed readers). The 180 px apple-touch-icon.png is the full logo
// on the dark brown square (static/apple-touch-icon.src.svg).
const FaviconSVG = `<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 440 440"><circle cx="186" cy="186" r="180" fill="#fff3e0"/><path d="M290,290L368,368" fill="none" stroke="#fff3e0" stroke-width="128" stroke-linecap="round" stroke-linejoin="round"/><path d="M290,290L368,368" fill="none" stroke="#2b1510" stroke-width="100" stroke-linecap="round" stroke-linejoin="round"/><path d="M290,290L368,368" fill="none" stroke="#e8793f" stroke-width="52" stroke-linecap="round" stroke-linejoin="round"/><circle cx="186" cy="186" r="166" fill="#2b1510"/><circle cx="186" cy="186" r="138" fill="#fff3e0"/><path d="M112,118L176,186L112,254" fill="none" stroke="#2b1510" stroke-width="40" stroke-linecap="round" stroke-linejoin="round"/><rect x="212" y="108" width="68" height="156" rx="8" fill="#e8793f"/></svg>
`

// FaviconPath is where the icon is served and linked.
const FaviconPath = "/favicon.svg"
