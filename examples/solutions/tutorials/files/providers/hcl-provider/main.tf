terraform {
  required_version = ">= 1.5.0"

  required_providers {
    aws = {
      source  = "hashicorp/aws"
      version = "~> 5.0"
    }
  }

  backend "s3" {
    bucket = "my-state-bucket"
    key    = "state.tfstate"
    region = "us-east-1"
  }
}

variable "region" {
  type        = string
  default     = "us-east-1"
  description = "Cloud region"
}

variable "environment" {
  type    = string
  default = "dev"
}

module "vpc" {
  source  = "terraform-aws-modules/vpc/aws"
  version = "5.0.0"
  name    = "main-vpc"
  cidr    = "10.0.0.0/16"
}

resource "aws_instance" "web" {
  ami           = "ami-12345678"
  instance_type = "t3.micro"

  tags = {
    Name = "web-server"
  }
}

output "web_instance_id" {
  value = aws_instance.web.id
}
