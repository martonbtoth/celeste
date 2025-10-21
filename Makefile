.PHONY: build run clean

build:
	go build -o celeste

run: build
	./celeste

clean:
	rm -f celeste
	rm -rf .ssh/
