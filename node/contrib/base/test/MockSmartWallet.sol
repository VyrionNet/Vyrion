// SPDX-License-Identifier: MIT
pragma solidity 0.8.24;

/// Test only: a minimal smart wallet shaped like Coinbase Smart Wallet for
/// signatures: ERC-1271 over a replay-safe hash bound to the wallet, with a
/// wrapped (non-65-byte) signature, and deployment through a CREATE2
/// factory (so wallets can sign before they exist: ERC-6492).
contract MockSmartWallet {
    address public immutable owner;

    constructor(address o) {
        owner = o;
    }

    function execute(address target, uint256 value, bytes calldata data) external payable {
        require(msg.sender == owner, "owner only");
        (bool ok, bytes memory ret) = target.call{value: value}(data);
        if (!ok) {
            assembly {
                revert(add(ret, 32), mload(ret))
            }
        }
    }

    function isValidSignature(bytes32 hash, bytes calldata wrapped) external view returns (bytes4) {
        (, bytes memory sig) = abi.decode(wrapped, (uint256, bytes));
        if (sig.length != 65) return 0xffffffff;
        bytes32 h = keccak256(abi.encode(hash, address(this)));
        bytes32 r;
        bytes32 s;
        uint8 v;
        assembly {
            r := mload(add(sig, 32))
            s := mload(add(sig, 64))
            v := byte(0, mload(add(sig, 96)))
        }
        return ecrecover(h, v, r, s) == owner ? bytes4(0x1626ba7e) : bytes4(0xffffffff);
    }

    receive() external payable {}
}

contract MockSmartWalletFactory {
    function createAccount(address owner) external returns (address) {
        return address(new MockSmartWallet{salt: bytes32(uint256(uint160(owner)))}(owner));
    }

    function getAddress(address owner) external view returns (address) {
        bytes32 h = keccak256(
            abi.encodePacked(
                bytes1(0xff), address(this), bytes32(uint256(uint160(owner))),
                keccak256(abi.encodePacked(type(MockSmartWallet).creationCode, abi.encode(owner)))
            )
        );
        return address(uint160(uint256(h)));
    }
}
