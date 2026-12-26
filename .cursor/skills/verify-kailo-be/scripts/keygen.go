package main

import (
	"fmt"

	"github.com/stellar/go-stellar-sdk/keypair"
)

func main() {
	for i := 0; i < 4; i++ {
		kp, err := keypair.Random()
		if err != nil {
			panic(err)
		}
		fmt.Printf("%s %s\n", kp.Address(), kp.Seed())
	}
}
