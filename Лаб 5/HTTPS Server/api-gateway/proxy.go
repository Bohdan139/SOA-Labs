package main

import (
	"net/http"
	"net/http/httputil"
	"net/url"
)

type httputilProxy struct {
	proxy *httputil.ReverseProxy
}

func newProxy(rawURL string) *httputilProxy {
	target, err := url.Parse(rawURL)
	if err != nil {
		panic(err)
	}
	if target.Scheme == "" || target.Host == "" {
		panic("proxy URL must be absolute")
	}
	return &httputilProxy{proxy: httputil.NewSingleHostReverseProxy(target)}
}

func (p *httputilProxy) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	p.proxy.ServeHTTP(w, r)
}
