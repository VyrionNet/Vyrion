// SPDX-License-Identifier: MIT
pragma solidity 0.8.24;

/// @title VyrionSigCheck
/// @notice Never deployed: run as the init code of an eth_call (no "to"),
/// it checks a signature by `signer` over `hash` and returns one byte,
/// 0x01 (valid) or 0x00. It accepts what wallets produce for personal_sign:
///  - a plain 65-byte ECDSA signature (an ordinary account);
///  - an ERC-1271 signature from a deployed smart wallet (Coinbase Smart
///    Wallet / the Base app, Safe, ...): signer.isValidSignature(hash, sig);
///  - an ERC-6492 signature from a smart wallet not deployed yet: it ends
///    with the 6492 magic and wraps (factory, factoryCalldata, innerSig);
///    the factory call deploys the wallet inside this simulation only,
///    then the inner signature is checked with ERC-1271.
/// Nothing is ever sent on chain: this runs only inside eth_call.
interface IERC1271 {
    function isValidSignature(bytes32 hash, bytes calldata signature) external view returns (bytes4);
}

contract VyrionSigCheck {
    bytes32 private constant ERC6492_MAGIC = 0x6492649264926492649264926492649264926492649264926492649264926492;
    bytes4 private constant ERC1271_OK = 0x1626ba7e;

    constructor(address signer, bytes32 hash, bytes memory sig) {
        bool ok = _check(signer, hash, sig);
        assembly {
            mstore(0, ok)
            return(31, 1)
        }
    }

    function _check(address signer, bytes32 hash, bytes memory sig) private returns (bool) {
        uint256 n = sig.length;
        if (n >= 32) {
            bytes32 tail;
            assembly {
                tail := mload(add(add(sig, 32), sub(n, 32)))
            }
            if (tail == ERC6492_MAGIC) {
                bytes memory body = new bytes(n - 32);
                assembly {
                    mcopy(add(body, 32), add(sig, 32), sub(n, 32))
                }
                (address factory, bytes memory factoryData, bytes memory inner) = abi.decode(body, (address, bytes, bytes));
                if (signer.code.length == 0) {
                    (bool deployed,) = factory.call(factoryData);
                    deployed; // checked below: no code means no wallet
                }
                sig = inner;
            }
        }
        if (signer.code.length > 0) {
            try IERC1271(signer).isValidSignature(hash, sig) returns (bytes4 r) {
                return r == ERC1271_OK;
            } catch {
                return false;
            }
        }
        if (sig.length != 65) {
            return false;
        }
        bytes32 r_;
        bytes32 s_;
        uint8 v_;
        assembly {
            r_ := mload(add(sig, 32))
            s_ := mload(add(sig, 64))
            v_ := byte(0, mload(add(sig, 96)))
        }
        if (v_ < 27) {
            v_ += 27;
        }
        address got = ecrecover(hash, v_, r_, s_);
        return got != address(0) && got == signer;
    }
}
