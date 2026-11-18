package oasetup

// ReceiptFeatures are the optional MSI features of the 0.8.0 and 0.8.1
// Windows installers, in the order the upgrade receipt writes them. The
// component table marks the same rows receipt_feature; a test keeps the two
// equal.
var ReceiptFeatures = []receiptFeature{
	{Feature: "LocalStores", Key: "local_stores", Provider: "local-stores", Program: "inventoryd.exe"},
	{Feature: "LemonadeImage", Key: "lemonade_image", Provider: "lemonade-image", Program: "lemonaded.exe"},
}
