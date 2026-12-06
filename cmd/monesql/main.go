// Command monesql is an interactive SQL client for MoneDB (like psql).
package main

import (
	"bufio"
	"flag"
	"fmt"
	"net"
	"os"
	"strings"
)

func main() {
	addr := flag.String("addr", "127.0.0.1:5433", "MoneDB server address")
	flag.Parse()

	conn, err := net.Dial("tcp", *addr)
	if err != nil {
		fmt.Fprintf(os.Stderr, "monesql: cannot connect to %s: %v\n", *addr, err)
		os.Exit(1)
	}
	defer conn.Close()

	fmt.Printf("monesql — connected to %s. Type \\q to quit.\n", *addr)

	stdin := bufio.NewScanner(os.Stdin)
	reply := bufio.NewReader(conn)
	for {
		fmt.Print("monedb=> ")
		if !stdin.Scan() {
			return
		}
		line := strings.TrimSpace(stdin.Text())
		if line == "" {
			continue
		}
		if line == `\q` {
			return
		}
		if _, err := fmt.Fprintln(conn, line); err != nil {
			fmt.Fprintf(os.Stderr, "monesql: write: %v\n", err)
			return
		}
		// A response is made of several lines and ends with an empty line.
		for {
			resp, err := reply.ReadString('\n')
			if err != nil {
				fmt.Fprintf(os.Stderr, "monesql: read: %v\n", err)
				return
			}
			if resp == "\n" {
				break
			}
			fmt.Print(resp)
		}
	}
}
