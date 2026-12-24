# tools/linux-diag/Makefile — build e instalacion de las sondas de red.
#
# El repo es la SOT: ~/.local/bin/ mantiene symlinks a estos ficheros, no
# copias (antes eran dos copias identicas con mtime distinto => divergencia
# silenciosa).
#
#   make dns-probe   # compila la sonda DNS en Go
#   make install     # symlinks en ~/.local/bin + binario de la sonda
#   make check       # sintaxis bash de los scripts
BIN := $(HOME)/.local/bin

.PHONY: all dns-probe install check clean

all: dns-probe

dns-probe:
	cd dnsprobe && go build -trimpath -o $(BIN)/lzt-dns-probe .

install: dns-probe
	ln -sfn $(CURDIR)/lzt-netdiag    $(BIN)/lzt-netdiag
	ln -sfn $(CURDIR)/lzt-wan-bloat  $(BIN)/lzt-wan-bloat
	ln -sfn $(CURDIR)/lzt-net-topo   $(BIN)/lzt-net-topo
	ln -sfn $(CURDIR)/lzt-net-ab     $(BIN)/lzt-net-ab

check:
	bash -n lzt-netdiag
	bash -n lzt-wan-bloat
	bash -n lzt-net-topo
	bash -n lzt-net-ab
	cd dnsprobe && go vet ./...

clean:
	rm -f $(BIN)/lzt-dns-probe
