// Servidor origen mínimo para pruebas locales sin Docker (en Docker se usa Nginx).
package main

import (
	"flag"
	"log"
	"net/http"
)

func main() {
	addr := flag.String("addr", ":8081", "dirección de escucha")
	dir := flag.String("dir", "origin", "directorio raíz; los archivos se sirven bajo /files/")
	flag.Parse()
	http.Handle("/files/", http.StripPrefix("/files/", http.FileServer(http.Dir(*dir+"/files"))))
	log.Printf("origen en %s sirviendo %s/files", *addr, *dir)
	log.Fatal(http.ListenAndServe(*addr, nil))
}
