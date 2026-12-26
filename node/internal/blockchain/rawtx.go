package blockchain

import (
	"bytes"
	"encoding/hex"
	"errors"
	"fmt"
	"strings"
)

// Raw transfers (createrawtransaction, signrawtransactionwithwallet and the
// offline signer): an unsigned transfer is the usual encoding with an empty
// signature, and with an empty public key when the node creating it does not
// know the sender's key.

// DecodeUnsigned parses a transfer for signing and checks its network.
func DecodeUnsigned(h string, magic uint32) (*Tx, error) {
	raw, err := hex.DecodeString(strings.TrimSpace(h))
	if err != nil {
		return nil, errors.New("invalid hex")
	}
	t, err := DecodeTx(raw)
	if err != nil {
		return nil, err
	}
	if t.Kind != TxTransfer {
		return nil, errors.New("only transfers can be signed this way")
	}
	if t.Chain != magic {
		return nil, errors.New("this transaction is for another network")
	}
	return t, nil
}

// SignTransfer signs t with k. If t names a sender key already, k must be
// that key, and the fee must cover the signed size at minRate (units/byte).
func SignTransfer(t *Tx, k Key, minRate uint64) error {
	before := append([]byte(nil), t.PubKey...)
	t.Sig = nil
	t.Sign(k)
	if len(before) > 0 && !bytes.Equal(before, t.PubKey) {
		return errors.New("this transaction is for another sender key")
	}
	if need := FeeFor(t, minRate); t.Fee < need {
		return fmt.Errorf("fee %s VYRN is below the %s VYRN this transaction needs once signed; create it again with a higher fee", coins(t.Fee), coins(need))
	}
	if !t.VerifySig() {
		return errors.New("signing failed")
	}
	return nil
}

func coins(u uint64) string { return fmt.Sprintf("%d.%08d", u/Coin, u%Coin) }
