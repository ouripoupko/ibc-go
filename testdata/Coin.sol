// SPDX-License-Identifier: MIT
pragma solidity ^0.8.24;

/// Test contract for contract events (logs): a currency that emits a Transfer
/// for every payment.
contract Coin {
    mapping(address => uint256) public balanceOf;

    event Transfer(address indexed from, address indexed to, uint256 amount);
    event Note(string indexed tag, string text);

    constructor(uint256 supply) {
        balanceOf[msg.sender] = supply;
        emit Transfer(address(0), msg.sender, supply);
    }

    /// Emits before it checks the balance: a refused payment must leave no log.
    function transfer(address to, uint256 amount) external returns (bool) {
        emit Transfer(msg.sender, to, amount);
        require(balanceOf[msg.sender] >= amount, "insufficient balance");
        balanceOf[msg.sender] -= amount;
        balanceOf[to] += amount;
        return true;
    }

    /// Anyone may join as a guest.
    function approve_guest(address) external pure returns (bool) {
        return true;
    }

    /// An indexed string is kept as its hash.
    function note(string calldata tag, string calldata text) external {
        emit Note(tag, text);
    }
}
