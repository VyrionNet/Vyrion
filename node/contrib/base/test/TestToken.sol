// SPDX-License-Identifier: MIT
pragma solidity 0.8.24;

/// A USDC-like token for tests only (6 decimals). It can freeze addresses
/// (like USDC's blacklist) and can take a fee on transfers (to check that
/// VyrionHTLC refuses such tokens). Never deployed on a real network.
contract TestToken {
    string public constant name = "Test USD Coin";
    string public constant symbol = "USDC";
    uint8 public constant decimals = 6;
    uint256 public totalSupply;
    mapping(address => uint256) public balanceOf;
    mapping(address => mapping(address => uint256)) public allowance;
    mapping(address => bool) public frozen;
    uint256 public feeBps;

    event Transfer(address indexed from, address indexed to, uint256 value);
    event Approval(address indexed owner, address indexed spender, uint256 value);

    function mint(address to, uint256 amount) external {
        totalSupply += amount;
        balanceOf[to] += amount;
        emit Transfer(address(0), to, amount);
    }

    function setFrozen(address who, bool f) external {
        frozen[who] = f;
    }

    function setFee(uint256 bps) external {
        feeBps = bps;
    }

    function approve(address spender, uint256 amount) external returns (bool) {
        allowance[msg.sender][spender] = amount;
        emit Approval(msg.sender, spender, amount);
        return true;
    }

    function transfer(address to, uint256 amount) external returns (bool) {
        _move(msg.sender, to, amount);
        return true;
    }

    function transferFrom(address from, address to, uint256 amount) external returns (bool) {
        uint256 a = allowance[from][msg.sender];
        require(a >= amount, "allowance");
        allowance[from][msg.sender] = a - amount;
        _move(from, to, amount);
        return true;
    }

    function _move(address from, address to, uint256 amount) private {
        require(!frozen[from] && !frozen[to], "frozen");
        require(balanceOf[from] >= amount, "balance");
        uint256 fee = (amount * feeBps) / 10000;
        balanceOf[from] -= amount;
        balanceOf[to] += amount - fee;
        totalSupply -= fee;
        emit Transfer(from, to, amount - fee);
    }
}

/// Test helper: a contract that tries to re-enter VyrionHTLC when it
/// receives ETH.
interface IHTLC {
    function lock(address receiver, address token, uint256 amount, bytes32 hash, uint64 expiry) external payable returns (bytes32);
    function refund(bytes32 id) external;
    function claim(bytes32 id, bytes32 secret) external;
}

contract Reenter {
    IHTLC public htlc;
    bytes32 public id;
    bytes32 public secret;
    uint256 public calls;

    constructor(address h) {
        htlc = IHTLC(h);
    }

    function lockFor(address receiver, bytes32 hash, uint64 expiry) external payable {
        id = htlc.lock{value: msg.value}(receiver, address(0), msg.value, hash, expiry);
    }

    function setTarget(bytes32 i, bytes32 s) external {
        id = i;
        secret = s;
    }

    receive() external payable {
        calls++;
        if (calls < 3) {
            if (secret != bytes32(0)) htlc.claim(id, secret);
            else htlc.refund(id);
        }
    }
}
