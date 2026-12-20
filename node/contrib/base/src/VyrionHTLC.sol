// SPDX-License-Identifier: MIT
pragma solidity 0.8.24;

/// @title VyrionHTLC — hash time locks for Vyrion atomic swaps on Base
/// @notice Vyrion 0.23.0. Build with the settings in foundry.toml (wallets
/// check the deployed code byte for byte); see docs/BASE-DEPLOY.md.
///
/// One shared contract holds every swap lock, for native ETH and for
/// allow-listed ERC-20 tokens (USDC). It has no owner, no admin keys, no
/// upgrades, no fees and no pause: once deployed nobody, including its
/// deployer, can change it or touch locked funds.
///
///   lock    the payer locks `amount` of `token` (address(0) = ETH) for
///           `receiver` behind `hash` = sha256(secret) until `expiry`.
///   claim   before expiry, anyone who knows the 32-byte secret can send the
///           funds to the receiver. The secret is published in the Claimed
///           event and stored in `secrets`, where the other side reads it.
///   refund  from expiry on, anyone can send the funds back to the payer.
///
/// sha256 (not keccak256) matches the hash Vyrion's hash locks and the
/// Bitcoin-style HTLCs use, so one secret works on every chain of a swap.
/// A lock's id is computed from its terms, so both wallets can compute it
/// and the receiver's wallet checks the stored terms before locking.
/// `locks(id)` returns (sender, receiver, token, amount, hash, expiry,
/// state, lockedAt) and `secrets(id)` the secret, so wallets need no event
/// logs (which public RPC servers often limit).
interface IERC20 {
    function transfer(address to, uint256 amount) external returns (bool);
    function transferFrom(address from, address to, uint256 amount) external returns (bool);
    function balanceOf(address who) external view returns (uint256);
}

contract VyrionHTLC {
    enum State {
        None,
        Locked,
        Claimed,
        Refunded
    }

    struct Lock {
        address sender;
        address receiver;
        address token; // address(0) = native ETH
        uint256 amount;
        bytes32 hash; // sha256(secret)
        uint64 expiry; // unix time: claim before it, refund from it
        State state;
        uint64 lockedAt; // block number of the lock (for confirmations)
    }

    /// The only ERC-20 accepted (USDC on Base), fixed at deployment.
    address public immutable usdc;

    mapping(bytes32 => Lock) public locks;
    mapping(bytes32 => bytes32) public secrets; // lock id => secret, once claimed

    event Locked(bytes32 indexed id, address indexed sender, address indexed receiver, address token, uint256 amount, bytes32 hash, uint64 expiry);
    event Claimed(bytes32 indexed id, bytes32 secret);
    event Refunded(bytes32 indexed id);

    error BadTerms();
    error Exists();
    error NotLocked();
    error WrongSecret();
    error Expired();
    error NotExpired();
    error TransferFailed();

    constructor(address usdc_) {
        usdc = usdc_;
    }

    /// The id of a lock with these terms.
    function lockId(address sender, address receiver, address token, uint256 amount, bytes32 hash, uint64 expiry) public pure returns (bytes32) {
        return keccak256(abi.encode(sender, receiver, token, amount, hash, expiry));
    }

    function lock(address receiver, address token, uint256 amount, bytes32 hash, uint64 expiry) external payable returns (bytes32 id) {
        if (receiver == address(0) || receiver == msg.sender || amount == 0 || hash == bytes32(0)) revert BadTerms();
        if (expiry <= block.timestamp || expiry > block.timestamp + 7 days) revert BadTerms();
        if (token != address(0) && token != usdc) revert BadTerms();
        id = lockId(msg.sender, receiver, token, amount, hash, expiry);
        if (locks[id].state != State.None) revert Exists();

        if (token == address(0)) {
            if (msg.value != amount) revert BadTerms();
        } else {
            if (msg.value != 0) revert BadTerms();
            uint256 before = IERC20(token).balanceOf(address(this));
            _safeTransferFrom(token, msg.sender, address(this), amount);
            // exactly `amount` must arrive (no fee-on-transfer surprises)
            if (IERC20(token).balanceOf(address(this)) - before != amount) revert BadTerms();
        }

        locks[id] = Lock(msg.sender, receiver, token, amount, hash, expiry, State.Locked, uint64(block.number));
        emit Locked(id, msg.sender, receiver, token, amount, hash, expiry);
    }

    function claim(bytes32 id, bytes32 secret) external {
        Lock storage l = locks[id];
        if (l.state != State.Locked) revert NotLocked();
        if (block.timestamp >= l.expiry) revert Expired();
        if (sha256(abi.encodePacked(secret)) != l.hash) revert WrongSecret();
        l.state = State.Claimed; // effects before the transfer (no reentrancy)
        secrets[id] = secret;
        emit Claimed(id, secret);
        _pay(l.token, l.receiver, l.amount);
    }

    function refund(bytes32 id) external {
        Lock storage l = locks[id];
        if (l.state != State.Locked) revert NotLocked();
        if (block.timestamp < l.expiry) revert NotExpired();
        l.state = State.Refunded;
        emit Refunded(id);
        _pay(l.token, l.sender, l.amount);
    }

    function _pay(address token, address to, uint256 amount) private {
        if (token == address(0)) {
            (bool ok, ) = to.call{value: amount}("");
            if (!ok) revert TransferFailed();
        } else {
            _safeTransfer(token, to, amount);
        }
    }

    // Tokens that return nothing or false are both handled.
    function _safeTransfer(address token, address to, uint256 amount) private {
        (bool ok, bytes memory data) = token.call(abi.encodeWithSelector(IERC20.transfer.selector, to, amount));
        if (!ok || (data.length != 0 && !abi.decode(data, (bool)))) revert TransferFailed();
    }

    function _safeTransferFrom(address token, address from, address to, uint256 amount) private {
        (bool ok, bytes memory data) = token.call(abi.encodeWithSelector(IERC20.transferFrom.selector, from, to, amount));
        if (!ok || (data.length != 0 && !abi.decode(data, (bool)))) revert TransferFailed();
    }
}
