package identity

import (
	"bytes"

	ethcommon "github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/crypto"
)

// One signature over several messages signs the root of a Merkle tree whose
// leaves are the messages' EIP-712 digests. Each message then travels with
// its own proof (Envelope.Proof): a partner checking a node's grant sees that
// grant and the hashes on its path, and nothing of the other messages (each
// message has a random nonce, so the hashes do not let anyone guess them).
//
// An inner node is keccak256(0x01 ‖ the smaller child ‖ the larger), so a
// proof needs no left/right flags; leaves are EIP-712 digests, which hash
// 0x1901 ‖ …, so an inner node is never taken for a message. A level with
// an odd number of nodes moves its last node up unchanged. A tree of one
// leaf is that leaf: a single message signed alone has no proof.

// maxProof bounds a proof's length, and so a tree's leaves (2^maxProof).
const maxProof = 16

// merkleParent is the inner node above a and b.
func merkleParent(a, b ethcommon.Hash) ethcommon.Hash {
	if bytes.Compare(a[:], b[:]) > 0 {
		a, b = b, a
	}
	return crypto.Keccak256Hash([]byte{0x01}, a[:], b[:])
}

// MerkleRoot is the root of the tree that leaf and its proof are in.
func MerkleRoot(leaf ethcommon.Hash, proof []ethcommon.Hash) ethcommon.Hash {
	h := leaf
	for _, p := range proof {
		h = merkleParent(h, p)
	}
	return h
}

// MerkleTree returns the root of the tree of leaves, in order, and each
// leaf's proof.
func MerkleTree(leaves []ethcommon.Hash) (ethcommon.Hash, [][]ethcommon.Hash) {
	proofs := make([][]ethcommon.Hash, len(leaves))
	level := make([]ethcommon.Hash, len(leaves))
	copy(level, leaves)
	// under[i]: the leaves under node i of the current level.
	under := make([][]int, len(leaves))
	for i := range under {
		under[i] = []int{i}
	}
	for len(level) > 1 {
		next := make([]ethcommon.Hash, 0, (len(level)+1)/2)
		nextUnder := make([][]int, 0, cap(next))
		for i := 0; i < len(level); i += 2 {
			if i+1 == len(level) {
				next = append(next, level[i])
				nextUnder = append(nextUnder, under[i])
				break
			}
			for _, leaf := range under[i] {
				proofs[leaf] = append(proofs[leaf], level[i+1])
			}
			for _, leaf := range under[i+1] {
				proofs[leaf] = append(proofs[leaf], level[i])
			}
			next = append(next, merkleParent(level[i], level[i+1]))
			nextUnder = append(nextUnder, append(under[i], under[i+1]...))
		}
		level, under = next, nextUnder
	}
	if len(level) == 0 {
		return ethcommon.Hash{}, proofs
	}
	return level[0], proofs
}
