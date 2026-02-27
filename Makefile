BINARY = github-tui
PREFIX = /usr/local/bin

build:
	go build -o $(BINARY) .

install: build
	sudo cp $(BINARY) $(PREFIX)/$(BINARY)

clean:
	rm -f $(BINARY)

.PHONY: build install clean
