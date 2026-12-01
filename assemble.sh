#!/bin/sh
cat main.go.part0 main.go.part1 main.go.part2 > main.go
echo "assembled main.go ($(wc -c < main.go) bytes)"
